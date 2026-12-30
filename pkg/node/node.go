// Copyright 2020 The Swarm Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

// Package node defines the concept of a Bee node
// by bootstrapping and injecting all necessary
// dependencies.
package node

import (
	"context"
	"crypto/ecdsa"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	stdlog "log"
	"math/big"
	"net"
	"net/http"
	"path/filepath"
	"runtime"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	"github.com/ethereum/go-ethereum/accounts/abi"
	"github.com/ethereum/go-ethereum/common"
	bee "github.com/ethersphere/bee/v2"
	"github.com/ethersphere/bee/v2/pkg/accesscontrol"
	"github.com/ethersphere/bee/v2/pkg/accounting"
	"github.com/ethersphere/bee/v2/pkg/addressbook"
	"github.com/ethersphere/bee/v2/pkg/api"
	"github.com/ethersphere/bee/v2/pkg/bps"
	"github.com/ethersphere/bee/v2/pkg/chaincheck"
	"github.com/ethersphere/bee/v2/pkg/chainprofile"
	"github.com/ethersphere/bee/v2/pkg/config"
	"github.com/ethersphere/bee/v2/pkg/crypto"
	"github.com/ethersphere/bee/v2/pkg/feeds/factory"
	"github.com/ethersphere/bee/v2/pkg/gsoc"
	"github.com/ethersphere/bee/v2/pkg/hive"
	"github.com/ethersphere/bee/v2/pkg/log"
	"github.com/ethersphere/bee/v2/pkg/metrics"
	"github.com/ethersphere/bee/v2/pkg/p2p"
	"github.com/ethersphere/bee/v2/pkg/p2p/libp2p"
	"github.com/ethersphere/bee/v2/pkg/pingpong"
	"github.com/ethersphere/bee/v2/pkg/postage"
	"github.com/ethersphere/bee/v2/pkg/postage/batchservice"
	"github.com/ethersphere/bee/v2/pkg/postage/batchstore"
	"github.com/ethersphere/bee/v2/pkg/postage/listener"
	"github.com/ethersphere/bee/v2/pkg/postage/postagecontract"
	"github.com/ethersphere/bee/v2/pkg/postage/snapshot"
	"github.com/ethersphere/bee/v2/pkg/postage/snapshot/archive"
	"github.com/ethersphere/bee/v2/pkg/pricer"
	"github.com/ethersphere/bee/v2/pkg/pricing"
	"github.com/ethersphere/bee/v2/pkg/providers"
	"github.com/ethersphere/bee/v2/pkg/pss"
	"github.com/ethersphere/bee/v2/pkg/puller"
	"github.com/ethersphere/bee/v2/pkg/pullsync"
	"github.com/ethersphere/bee/v2/pkg/pusher"
	"github.com/ethersphere/bee/v2/pkg/pushsync"
	"github.com/ethersphere/bee/v2/pkg/resolver/multiresolver"
	"github.com/ethersphere/bee/v2/pkg/retrieval"
	"github.com/ethersphere/bee/v2/pkg/salud"
	"github.com/ethersphere/bee/v2/pkg/settlement/pseudosettle"
	"github.com/ethersphere/bee/v2/pkg/settlement/swap"
	"github.com/ethersphere/bee/v2/pkg/settlement/swap/chequebook"
	"github.com/ethersphere/bee/v2/pkg/settlement/swap/erc20"
	"github.com/ethersphere/bee/v2/pkg/settlement/swap/priceoracle"
	"github.com/ethersphere/bee/v2/pkg/stabilization"
	"github.com/ethersphere/bee/v2/pkg/status"
	"github.com/ethersphere/bee/v2/pkg/steward"
	"github.com/ethersphere/bee/v2/pkg/storage"
	"github.com/ethersphere/bee/v2/pkg/storageincentives"
	"github.com/ethersphere/bee/v2/pkg/storageincentives/redistribution"
	"github.com/ethersphere/bee/v2/pkg/storageincentives/staking"
	"github.com/ethersphere/bee/v2/pkg/storer"
	"github.com/ethersphere/bee/v2/pkg/swarm"
	"github.com/ethersphere/bee/v2/pkg/topology"
	"github.com/ethersphere/bee/v2/pkg/topology/kademlia"
	"github.com/ethersphere/bee/v2/pkg/topology/lightnode"
	"github.com/ethersphere/bee/v2/pkg/tracing"
	"github.com/ethersphere/bee/v2/pkg/transaction"
	"github.com/ethersphere/bee/v2/pkg/util/abiutil"
	"github.com/ethersphere/bee/v2/pkg/util/ioutil"
	"github.com/ethersphere/bee/v2/pkg/util/nbhdutil"
	"github.com/ethersphere/bee/v2/pkg/util/syncutil"
	"github.com/hashicorp/go-multierror"
	ma "github.com/multiformats/go-multiaddr"
	"github.com/prometheus/client_golang/prometheus"
	"golang.org/x/crypto/sha3"
	"golang.org/x/net/idna"
)

// LoggerName is the tree path name of the logger for this package.
const LoggerName = "node"

type Bee struct {
	logger                   log.Logger
	p2pService               io.Closer
	p2pHalter                p2p.Halter
	ctxCancel                context.CancelFunc
	apiCloser                io.Closer
	apiServer                *http.Server
	apiServiceCloser         io.Closer
	resolverCloser           io.Closer
	errorLogWriter           io.Writer
	tracerCloser             io.Closer
	stateStoreCloser         io.Closer
	stamperStoreCloser       io.Closer
	localstoreCloser         io.Closer
	topologyCloser           io.Closer
	topologyHalter           topology.Halter
	pusherCloser             io.Closer
	pullerCloser             io.Closer
	accountingCloser         io.Closer
	pullSyncCloser           io.Closer
	pssCloser                io.Closer
	gsocCloser               io.Closer
	bpsCloser                io.Closer
	transactionMonitorCloser io.Closer
	transactionCloser        io.Closer
	listenerCloser           io.Closer
	postageServiceCloser     io.Closer
	priceOracleCloser        io.Closer
	hiveCloser               io.Closer
	saludCloser              io.Closer
	storageIncetivesCloser   io.Closer
	pushSyncCloser           io.Closer
	retrievalCloser          io.Closer
	providersCloser          io.Closer
	stabilizationDetector    io.Closer
	shutdownInProgress       bool
	shutdownMutex            sync.Mutex
	syncingStopped           *syncutil.Signaler
	accesscontrolCloser      io.Closer
	ethClientCloser          func()
	// revealGuard is the storage-lottery Revealer, set as soon as it is
	// built, so a stop can wait for a pending reveal.
	revealGuard       revealGuard
	stopWaitForReveal bool
	// stopProgressInterval and stopProgressWarnAfter time the stop progress
	// line; zero means the packaged values. Fields so a test can shorten
	// them (#1053).
	stopProgressInterval  time.Duration
	stopProgressWarnAfter time.Duration
}

// revealGuard is what Shutdown needs of the storage-lottery Revealer.
type revealGuard interface {
	storageincentives.RevealGuard
	// BeginShutdown refuses commits from now on.
	BeginShutdown()
	// WaitBudget is how long a pending reveal can still take; 0 when none
	// is pending.
	WaitBudget() time.Duration
	io.Closer
}

// NodeMode represents the operational mode of a Bee node as configured by the operator.
type NodeMode string

const (
	FullMode       NodeMode = "full"
	LightMode      NodeMode = "light"
	UltraLightMode NodeMode = "ultra-light"
)

func (m NodeMode) IsValid() bool {
	switch m {
	case FullMode, LightMode, UltraLightMode:
		return true
	}
	return false
}

type Options struct {
	Addr                     string
	AllowPrivateCIDRs        bool
	APIAddr                  string
	EnableWSS                bool
	WSSAddr                  string
	AutoTLSStorageDir        string
	BlockchainRpcEndpoints   []string
	BlockchainRpcDialTimeout time.Duration
	BlockchainRpcTLSTimeout  time.Duration
	BlockchainRpcIdleTimeout time.Duration
	BlockchainRpcKeepalive   time.Duration
	BlockProfile             bool
	BlockTime                time.Duration
	// BlockTimeSet reports that the operator set block-time explicitly. Then
	// BlockTime is used as is; otherwise it is only the starting value until
	// the chain's block time has been observed (#540).
	BlockTimeSet bool
	// ChainProfile is the resolved chain profile (#902): the contracts,
	// tokens and chain settings the node uses. Nil selects the profile the
	// network ID selects, with no flags applied.
	ChainProfile *chainprofile.Profile
	// ChainProfileFallback is the profile the network ID selects, with the
	// flags applied. A start refused by the chain-ID check is built from it
	// until the refusal is raised.
	ChainProfileFallback *chainprofile.Profile
	// ChainProfileRefusal is a refusal found while loading the chain
	// profile, or nil.
	ChainProfileRefusal error
	// ChainProfileLotteryRefusal is a refusal found while loading the chain
	// profile that applies only when the storage incentives run, or nil.
	ChainProfileLotteryRefusal error
	// PostageConfirmationDepth is how many blocks behind the chain head postage
	// events must be before they are applied (#545). At least 1.
	PostageConfirmationDepth uint64
	// PostageStallShutdown stops the node once its batch store has been
	// stale this long (#583). Zero, the default, never stops it: a stale node
	// stays up in a degraded state.
	PostageStallShutdown time.Duration
	// PostageSyncBlockRange is the largest page of the postage listener's
	// adaptive pager (postage-sync-block-range). Zero uses the default.
	PostageSyncBlockRange uint64
	// PushsyncRepeatFastPath answers a pushed chunk already in the reserve
	// with the same stamp without stamp validation, without a reserve put
	// and with a cached receipt signature (#969). Off keeps the full path.
	PushsyncRepeatFastPath bool
	// PushsyncWidenOnWantSelf makes a forwarder try a closer reachable peer
	// that is not healthy before storing a pushed chunk as "want self"
	// (#979). Unlike Bee v2.8.4 it never widens to unreachable peers, which
	// may send the chunk back. Off keeps the earlier behaviour.
	PushsyncWidenOnWantSelf bool
	// PushsyncWaitOnOverdraft makes a forwarder wait for the overdraft
	// refresh, at most 3 times, before storing a pushed chunk as "want
	// self", as Bee v2.8.4 does without the cap (#986).
	PushsyncWaitOnOverdraft bool
	// StopWaitForReveal makes a stop wait for a pending storage-lottery
	// reveal, bounded by the end of its reveal phase (#725).
	StopWaitForReveal               bool
	BlockSyncInterval               uint64
	BootnodeMode                    bool
	Bootnodes                       []string
	CacheCapacity                   uint64
	AutoTLSCAEndpoint               string
	ChainID                         int64
	ChequebookEnable                bool
	ChequebookVerification          bool
	ChequebookMinBalance            string
	CORSAllowedOrigins              []string
	DataDir                         string
	DBBlockCacheCapacity            uint64
	DBDisableSeeksCompaction        bool
	StorageEngine                   string
	ReserveProofMode                string
	DBOpenFilesLimit                uint64
	DBWriteBufferSize               uint64
	DBCompactionL0Trigger           int
	DBWriteSlowdownTrigger          int
	DBWritePauseTrigger             int
	EnableStorageIncentives         bool
	FirstBlockReveal                bool
	EnableWS                        bool
	AutoTLSDomain                   string
	AutoTLSRegistrationEndpoint     string
	FullNodeMode                    bool
	LightNodeLimit                  int
	UltraLightNodeLimit             int
	P2PMaxConnectionsPerIP          int
	P2PConnectionRatePerIP          float64
	P2PConnectionBurstPerIP         int
	P2PInboundConnectionRate        float64
	P2PInboundConnectionBurst       int
	P2PInboundConnectionLimitSet    bool
	P2PStreamLimits                 libp2p.StreamLimitOptions
	GasLimitFallback                uint64
	Logger                          log.Logger
	MinimumGasTipCap                uint64
	MinimumStorageRadius            uint
	MutexProfile                    bool
	NATAddr                         string
	NATWSSAddr                      string
	NeighborhoodSuggester           string
	PaymentEarly                    int64
	PaymentThreshold                string
	PaymentTolerance                int64
	RefreshAllowanceAccrual         string
	PriceOracleAddress              string
	ReserveCapacityDoubling         int
	MaxReserveCapacityDoubling      int
	ReserveCapacity                 uint64
	StakeRecoveryOnStartup          string
	RedistributionSyncRateThreshold int
	ResolverConnectionCfgs          []multiresolver.ConnectionConfig
	Resync                          bool
	RetrievalCaching                bool
	LocalIngestEnable               bool
	LocalIngestLimit                uint64
	ProvidersEnable                 bool
	ProvidersPaymentThreshold       string
	ProvidersCreditBudget           string
	SkipPostageSnapshot             bool
	StatestoreCacheCapacity         uint64
	StaticNodes                     []swarm.Address
	SwapEnable                      bool
	SwapFactoryAddress              string
	SwapInitialDeposit              string
	TargetNeighborhood              string
	TracingEnabled                  bool
	TracingEndpoint                 string
	TracingInsecure                 bool
	TracingCAFile                   string
	TracingProtocol                 string
	TracingSamplingRatio            float64
	TracingServiceName              string
	TrxDebugMode                    bool
	TransactionResetNonceFloor      bool
	WarmupTime                      time.Duration
	WelcomeMessage                  string
	SamplerReadConcurrency          int
	SamplerSortWindow               int
	ReserveHasConcurrency           int
	ReserveEvictionRate             int
	KademliaSaturationPeers         int
	KademliaOverSaturationPeers     int
	PullSyncMaxChunksPerSecond      int
	PullerMaxChunksPerSecond        int
	PullerRecalcPeersDur            time.Duration
	ReserveWakeUpDuration           time.Duration
	ReserveBatchSweepInterval       time.Duration
	WhitelistedWithdrawalAddress    []string
	// NodeMode is node-mode (Bee v2.8.4, #5596): empty when the option is
	// not set, and then FullNodeMode and the chain endpoints decide as
	// before. With it set, FullNodeMode is NodeMode == FullMode and an
	// ultra-light node runs without the chain backend.
	NodeMode NodeMode
	// BpsBroker enables the bps broker (Bee v2.8.4, #5626); full nodes only.
	BpsBroker bool
	// PostageSnapshotFile replaces the embedded postage snapshot (Bee
	// v2.8.4, #5629).
	PostageSnapshotFile string
	// FeeHistoryBlockCount is the eth_feeHistory block count of the fee
	// priority pricing (Bee v2.8.4, #5695); 0 uses the default.
	FeeHistoryBlockCount uint64
	// TransactionFeePriorityMin and TransactionFeePriorityMax bound the
	// Fee-Priority header of API transactions (Bee v2.8.4, #5695).
	TransactionFeePriorityMin string
	TransactionFeePriorityMax string
	// TransactionMinFeeCap and TransactionMaxFeeCap are
	// transaction-min-fee-cap and transaction-max-fee-cap, in wei; 0 is
	// off (#936).
	TransactionMinFeeCap uint64
	TransactionMaxFeeCap uint64
}

const (
	refreshRate                   = int64(4_500_000)          // accounting units refreshed per second
	lightFactor                   = 10                        // downscale payment thresholds and their change rate, and refresh rates by this for light nodes
	lightRefreshRate              = refreshRate / lightFactor // refresh rate used by / for light nodes
	basePrice                     = 10_000                    // minimal price for retrieval and pushsync requests of maximum proximity
	postageSyncingStallingTimeout = 10 * time.Minute          //
	postageSyncingBackoffTimeout  = 5 * time.Second           //
	startupBlockHeightChecks      = 3                         // number of probes at startup before declaring stored chainstate ahead of backend
	startupBlockHeightBackoff     = 5 * time.Second           // wait between startup block-height probes
	minPaymentThreshold           = 2 * refreshRate           // minimal accepted payment threshold of full nodes
	maxPaymentThreshold           = 24 * refreshRate          // maximal accepted payment threshold of full nodes
	mainnetNetworkID              = uint64(1)                 //
	// DefaultReserveWakeUpDuration is how long the reserve worker waits between
	// runs. Each run performs a full scan of the reserve, so at larger reserve
	// sizes the scan grows while the interval does not. See issue #58.
	DefaultReserveWakeUpDuration = 15 * time.Minute
	reserveMinEvictCount         = 1_000
	cacheMinEvictCount           = 10_000
	maxAllowedDoubling           = 1
)

// effectiveMaxDoubling clamps the configured maximum doubling to the compiled-in
// floor and validates the requested reserve capacity doubling against it. The
// floor is the stock value, so a node can always double once as stock bee does;
// a configured maximum below the floor, including the unset zero when Options is
// built directly, keeps the floor. The operator raises the maximum with
// --max-reserve-capacity-doubling. See issues #17 and #62.
func effectiveMaxDoubling(requested, configuredMax int) (int, error) {
	maxDoubling := configuredMax
	if maxDoubling < maxAllowedDoubling {
		maxDoubling = maxAllowedDoubling
	}
	if requested < 0 || requested > maxDoubling {
		return 0, fmt.Errorf("config reserve capacity doubling has to be between default: 0 and maximum: %d", maxDoubling)
	}
	return maxDoubling, nil
}

// ErrConfig marks an error that a restart cannot fix, because the
// configuration itself is wrong. It exists so the process can exit with a
// status the service unit refuses to restart on, rather than looping every few
// seconds (issue #490).
//
// Wrap ONLY validation failures. An unreachable chain endpoint, a peer failure
// or anything else transient must stay unwrapped, because a node whose provider
// is briefly down has to come back on its own. Widening this turns a passing
// outage into one that needs a human, which is worse than the loop it replaces.
var ErrConfig = errors.New("node: invalid configuration")

// validatePostageConfirmationDepth refuses a depth of 0, which would apply
// postage events from the chain head itself, where they can still be rolled
// back, and a depth above listener.MaxConfirmationDepth, which would stall
// postage syncing past its timeout and restart the node over and over (#545).
// Either is a configuration error, so the node stops instead of restarting on
// it. A value that is not a number reads as 0 and is refused the same way.
func validatePostageConfirmationDepth(depth uint64) error {
	if depth < 1 || depth > listener.MaxConfirmationDepth {
		return fmt.Errorf("%w: postage-confirmation-depth %d: must be a number from 1 to %d",
			ErrConfig, depth, listener.MaxConfirmationDepth)
	}
	return nil
}

// postageReadyForLottery reports whether the postage state allows playing the
// storage lottery: the batch store is not stale (#583). A sample taken on a
// stale batch store can disagree with the neighbourhood and freeze a staked
// node, so the agent skips the round instead.
func postageReadyForLottery(l postage.Listener) bool {
	if h, ok := l.(postage.SyncHealth); ok && h.Stale() {
		return false
	}
	return true
}

// validatePostageStallShutdown refuses a negative postage-stall-shutdown (#583).
// Zero means never stop; a positive duration stops the node once its batch
// store has been stale that long.
func validatePostageStallShutdown(d time.Duration) error {
	if d < 0 {
		return fmt.Errorf("%w: postage-stall-shutdown %s: must be 0 (never stop) or a positive duration",
			ErrConfig, d)
	}
	return nil
}

// runStakeRecoveryOnStartup optionally recovers stake left in retired staking
// contracts when the node starts (issue #256). The mode is off (the default,
// nothing happens), withdraw (recover to the wallet), or migrate (recover into
// the current contract). An invalid mode is a configuration error and stops
// startup; everything else never blocks or fails startup. The recovery runs in
// the background on its own context, so a slow or unreachable chain backend, or
// a node with no gas, cannot hold up or crash the node: it is logged and retried
// on the next start.
func runStakeRecoveryOnStartup(mode string, chainEnabled bool, svc staking.LegacyStakeService, logger log.Logger) error {
	switch mode {
	// "false" is accepted because YAML 1.1 coerces a bare off/on/yes/no to a
	// boolean, so the documented default written the obvious way,
	//
	//     stake-recovery-on-startup: off
	//
	// reaches this function as "false" and used to stop the node from starting
	// at all (issue #489). A YAML off can only have meant off, so accepting it
	// loses nothing.
	//
	// "true" is deliberately NOT accepted. It does not say whether withdraw or
	// migrate was wanted, and guessing on a setting that moves staked funds
	// would be worse than refusing to start.
	case "", "off", "false":
		return nil
	case string(staking.RecoverModeWithdraw), string(staking.RecoverModeMigrate):
	default:
		return fmt.Errorf("%w: stake-recovery-on-startup %q: must be off, withdraw or migrate. "+
			"Note that YAML reads a bare off, on, yes or no as a boolean, so write it quoted, "+
			"for example: stake-recovery-on-startup: \"off\"", ErrConfig, mode)
	}
	if !chainEnabled {
		logger.Warning("stake-recovery-on-startup is set but the chain is disabled; skipping legacy stake recovery")
		return nil
	}

	rmode := staking.RecoverMode(mode)
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Minute)
		defer cancel()
		logger.Info("recovering legacy stake at startup", "mode", mode)
		results, err := svc.RecoverAll(ctx, rmode)
		if err != nil {
			logger.Warning("legacy stake recovery at startup did not run; will retry on next start", "error", err)
			return
		}
		for _, r := range results {
			switch {
			case r.Error != "":
				logger.Warning("legacy stake recovery skipped a deployment; will retry on next start", "deployment", r.DeploymentID, "error", r.Error)
			case r.Phase == "done" && !r.AlreadyDone && r.Recovered != nil && r.Recovered.Sign() > 0:
				logger.Info("recovered legacy stake at startup", "deployment", r.DeploymentID, "mode", mode, "amount", r.Recovered)
			}
		}
	}()
	return nil
}

// syncedWithinThreshold reports whether the pull-sync rate is low enough for the
// node to consider itself fully synced, given the operator's configured threshold
// and this node's capacity doubling. A threshold of zero keeps the stock behavior
// exactly, requiring a rate of zero. A positive threshold is scaled by 2^doubling,
// since a node covering 2^doubling neighborhoods receives proportionally more
// chunk offers and its rate settles proportionally higher. Raising the threshold
// lets a large node participate in redistribution while still syncing, at the cost
// of committing an incomplete sample and being frozen. See issues #17 and #219.
func syncedWithinThreshold(rate float64, threshold, capacityDoubling int) bool {
	if threshold <= 0 {
		return rate == 0
	}
	return rate < float64(threshold)*float64(uint64(1)<<uint(capacityDoubling))
}

// tracingEnvironment maps a network id to the deployment.environment trace
// attribute. Unknown ids are reported as "private".
func tracingEnvironment(networkID uint64) string {
	switch networkID {
	case config.Mainnet.NetworkID:
		return "mainnet"
	case config.Testnet.NetworkID:
		return "testnet"
	default:
		return "private"
	}
}

// minReserveCapacity is the smallest reserve-capacity (#283) that still leaves
// room for a reserve sample; a value below this is rejected.
const minReserveCapacity = 4096

// effectiveReserveCapacity is the reserve capacity in chunks: the configured
// reserve-capacity (or the default constant when unset) with the doubling
// multiplied on top (#283).
func effectiveReserveCapacity(configured uint64, doubling int) int {
	base := storer.DefaultReserveCapacity
	if configured > 0 {
		base = int(configured)
	}
	return (1 << doubling) * base
}

// errNetworkRadiusUnknown is what a radius lookup returns to a caller that
// must not wait for the network storage radius to be learned.
var errNetworkRadiusUnknown = errors.New("node: network storage radius not known yet")

// radiusWithoutWaiting adapts a radius lookup that waits into one that does
// not. While known reports false it returns errNetworkRadiusUnknown at once
// and does NOT call wait; after that it delegates.
//
// See issue #398. The waiting lookup blocks until the radius is first
// received from peers, and retrieval calls it inside its per-chunk loop, for
// one purpose: deciding whether to fan a request out across the
// neighbourhood. That call site skips the fan-out when the lookup returns an
// error, so retrieval has nothing to wait for, and waiting there stopped
// every chunk of every download for the first seconds after a restart. The
// caller cannot tell a stalled download from a slow one, because the joiner
// reads a whole unit or none of it and a truncated read surfaces as a short
// body with HTTP 200.
//
// Pushsync and the reserve worker keep the waiting lookup: neither should act
// on a radius it does not have.
func radiusWithoutWaiting(known func() bool, wait func() (uint8, error)) func() (uint8, error) {
	return func() (uint8, error) {
		if !known() {
			return 0, errNetworkRadiusUnknown
		}
		return wait()
	}
}

func NewBee(
	ctx context.Context,
	addr string,
	publicKey *ecdsa.PublicKey,
	signer crypto.Signer,
	networkID uint64,
	logger log.Logger,
	libp2pPrivateKey,
	pssPrivateKey *ecdsa.PrivateKey,
	session accesscontrol.Session,
	o *Options,
) (b *Bee, err error) {
	// start time for node warmup duration measurement
	warmupStartTime := time.Now()
	var pullSyncStartTime time.Time

	nodeMetrics := newMetrics()
	// the chain checks' shared counter, registered once with the API's
	// metrics (#907)
	checkFailures := chaincheck.NewFailures()
	var startChecks startCheckReport

	if err := validatePublicAddress(o.NATAddr); err != nil {
		return nil, fmt.Errorf("invalid NAT address %s: %w", o.NATAddr, err)
	}

	profile := o.ChainProfile
	if profile == nil {
		p := chainprofile.ForNetworkID(networkID, o.BlockTime)
		profile = &p
	}

	// Refusals of the chain configuration are not returned here. They are
	// collected and raised right after the early reveal has started, so a
	// reveal owed at a refused restart is still sent before the node exits
	// (#902, spec section 12, "Where the start checks run").
	pending := o.ChainProfileRefusal
	if err := validatePostageConfirmationDepth(o.PostageConfirmationDepth); err != nil {
		pending = errors.Join(pending, err)
	}

	if err := validatePostageStallShutdown(o.PostageStallShutdown); err != nil {
		return nil, err
	}

	if err := validatePublicAddress(o.NATWSSAddr); err != nil {
		return nil, fmt.Errorf("invalid NAT WSS address %s: %w", o.NATWSSAddr, err)
	}

	// Reserve-proof-mode (#273). Empty and classic both select the whole-reserve
	// proof the network and the live contract expect. windowed is the
	// experimental sublinear proof from #271; in phase A it is not yet wired into
	// the redistribution agent, and it wins nothing on the live contract, so an
	// operator who sets it is warned.
	// reserve-capacity floor: it must be able to hold a reserve sample (#283).
	if o.ReserveCapacity > 0 && o.ReserveCapacity < minReserveCapacity {
		return nil, fmt.Errorf("reserve-capacity %d is below the minimum of %d chunks", o.ReserveCapacity, minReserveCapacity)
	}
	if o.ReserveProofMode == "" {
		o.ReserveProofMode = storer.ReserveProofModeClassic
	}
	if !storer.ValidReserveProofMode(o.ReserveProofMode) {
		return nil, fmt.Errorf("invalid reserve-proof-mode %q: use %q or %q", o.ReserveProofMode, storer.ReserveProofModeClassic, storer.ReserveProofModeWindowed)
	}
	if o.ReserveProofMode == storer.ReserveProofModeWindowed {
		logger.Warning("reserve-proof-mode set to windowed: an experimental sublinear reserve proof the live redistribution contract does not accept, so this node will not win redistribution rounds; use it only on a testnet or for research (#273)")
	}

	ctx, ctxCancel := context.WithCancel(ctx)
	defer func() {
		// if there's been an error on this function
		// we'd like to cancel the p2p context so that
		// incoming connections will not be possible
		if err != nil {
			ctxCancel()
		}
	}()

	// light nodes have zero warmup time for pull/pushsync protocols
	warmupTime := o.WarmupTime
	if !o.FullNodeMode {
		warmupTime = 0
	}

	sink := ioutil.WriterFunc(func(p []byte) (int, error) {
		logger.Error(nil, string(p))
		return len(p), nil
	})

	b = &Bee{
		logger:         logger,
		ctxCancel:      ctxCancel,
		errorLogWriter: sink,
		syncingStopped: syncutil.NewSignaler(),
	}

	defer func(b *Bee) {
		if err != nil {
			b.shutdownAfterBuildError(err)
		}
	}(b)

	if !o.FullNodeMode && o.BpsBroker {
		return nil, fmt.Errorf("bps broker is only allowed for full nodes")
	}

	if !o.FullNodeMode && o.ReserveCapacityDoubling != 0 {
		return nil, fmt.Errorf("reserve capacity doubling is only allowed for full nodes")
	}

	// The shallow-receipt tolerance this maximum also set is gone with Bee
	// v2.8.4's strict receipts (#5390); the check of the requested doubling
	// stays.
	if _, err := effectiveMaxDoubling(o.ReserveCapacityDoubling, o.MaxReserveCapacityDoubling); err != nil {
		return nil, err
	}

	// reserve-capacity sets the base the doubling multiplies; unset keeps the
	// default constant so an upgrading node is unchanged (#283).
	reserveCapacity := effectiveReserveCapacity(o.ReserveCapacity, o.ReserveCapacityDoubling)
	logger.Info("reserve capacity", "chunks", reserveCapacity, "configured", o.ReserveCapacity, "doubling", o.ReserveCapacityDoubling)

	stateStore, stateStoreMetrics, err := InitStateStore(logger, o.DataDir, o.StatestoreCacheCapacity)
	if err != nil {
		return nil, fmt.Errorf("init state store: %w", err)
	}

	// What the node last committed with (spec section 5.3): the early
	// reveal after a restart uses it, and check 1 accepts its chain.
	persistedChain, havePersistedChain, err := loadPersistedChain(logger, stateStore)
	if err != nil {
		return nil, err
	}

	pubKey, err := signer.PublicKey()
	if err != nil {
		return nil, fmt.Errorf("signer public key: %w", err)
	}

	nonce, nonceExists, err := overlayNonceExists(stateStore)
	if err != nil {
		return nil, fmt.Errorf("check presence of nonce: %w", err)
	}

	swarmAddress, err := crypto.NewOverlayAddress(*pubKey, networkID, nonce)
	if err != nil {
		return nil, fmt.Errorf("compute overlay address: %w", err)
	}

	targetNeighborhood := o.TargetNeighborhood
	if targetNeighborhood == "" && !nonceExists && o.NeighborhoodSuggester != "" {
		logger.Info("fetching target neighborhood from suggester", "url", o.NeighborhoodSuggester)
		targetNeighborhood, err = nbhdutil.FetchNeighborhood(&http.Client{}, o.NeighborhoodSuggester)
		if err != nil {
			return nil, fmt.Errorf("neighborhood suggestion: %w", err)
		}
	}

	var changedOverlay, resetReserve bool
	if targetNeighborhood != "" {
		neighborhood, err := swarm.ParseBitStrAddress(targetNeighborhood)
		if err != nil {
			return nil, fmt.Errorf("invalid neighborhood. %s", targetNeighborhood)
		}

		if swarm.Proximity(swarmAddress.Bytes(), neighborhood.Bytes()) < uint8(len(targetNeighborhood)) {
			// mine the overlay
			logger.Info("mining a new overlay address to target the selected neighborhood", "target", targetNeighborhood)
			newSwarmAddress, newNonce, err := nbhdutil.MineOverlay(ctx, *pubKey, networkID, targetNeighborhood)
			if err != nil {
				return nil, fmt.Errorf("mine overlay address: %w", err)
			}

			if nonceExists {
				logger.Info("Override nonce and clean state for neighborhood", "old_none", hex.EncodeToString(nonce), "new_nonce", hex.EncodeToString(newNonce))
				logger.Warning("you have another 10 seconds to change your mind and kill this process with CTRL-C...")
				time.Sleep(10 * time.Second)

				err := ioutil.RemoveContent(filepath.Join(o.DataDir, ioutil.DataPathKademlia))
				if err != nil {
					return nil, fmt.Errorf("delete %s: %w", ioutil.DataPathKademlia, err)
				}

				if err := stateStore.ClearForHopping(); err != nil {
					return nil, fmt.Errorf("clearing stateStore %w", err)
				}
				resetReserve = true
			}

			swarmAddress = newSwarmAddress
			nonce = newNonce
			err = setOverlay(stateStore, swarmAddress, nonce)
			if err != nil {
				return nil, fmt.Errorf("statestore: save new overlay: %w", err)
			}
			changedOverlay = true
		}
	}

	b.stateStoreCloser = stateStore
	// Check if the batchstore exists. If not, we can assume it's missing
	// due to a migration or it's a fresh install.
	batchStoreExists, err := batchStoreExists(stateStore)
	if err != nil {
		return nil, fmt.Errorf("batchstore: exists: %w", err)
	}
	// The batch service resets the store after a dirty shutdown, so a snapshot
	// applies then just as it does on a resync.
	dirtyShutdown, err := batchservice.DirtyShutdown(stateStore)
	if err != nil {
		return nil, fmt.Errorf("batchstore: dirty shutdown: %w", err)
	}
	rebuildBatchStore := o.Resync || dirtyShutdown

	addressbook := addressbook.New(stateStore)

	logger.Info("using overlay address", "address", swarmAddress)

	// this will set overlay if it was not set before
	if err = checkOverlay(stateStore, swarmAddress); err != nil {
		return nil, fmt.Errorf("check overlay address: %w", err)
	}

	tracer, tracerCloser, err := tracing.NewTracer(&tracing.Options{
		Enabled:        o.TracingEnabled,
		Endpoint:       o.TracingEndpoint,
		Insecure:       o.TracingInsecure,
		CAFile:         o.TracingCAFile,
		Protocol:       o.TracingProtocol,
		SamplingRatio:  o.TracingSamplingRatio,
		ServiceName:    o.TracingServiceName,
		ServiceVersion: bee.Version,
		Environment:    tracingEnvironment(networkID),
		InstanceID:     swarmAddress.String(),
		Logger:         logger,
	})
	if err != nil {
		return nil, fmt.Errorf("tracer: %w", err)
	}
	b.tracerCloser = tracerCloser

	var (
		chequebookService chequebook.Service = new(noOpChequebookService)
		chequeStore       chequebook.ChequeStore
		cashoutService    chequebook.CashoutService
		erc20Service      erc20.Service
	)

	chainEnabled := isChainEnabled(o, o.BlockchainRpcEndpoints, logger)

	if o.SwapEnable && !chainEnabled {
		return nil, errors.New("swap is enabled but the chain backend is not; provide --blockchain-rpc-endpoint or disable swap")
	}

	// The verifier checks peers' chequebooks over the chain backend; it does
	// not use this node's own chequebook.
	if o.ChequebookVerification && (!o.FullNodeMode || !chainEnabled) {
		return nil, fmt.Errorf("chequebook-verification requires full-node mode and an enabled chain backend (full_node=%t, chain_enabled=%t)", o.FullNodeMode, chainEnabled)
	}

	var batchStore postage.Storer = new(postage.NoOpBatchStore)
	var evictFn func([]byte) error

	if chainEnabled {
		batchStore, err = batchstore.New(
			stateStore,
			func(id []byte) error {
				return evictFn(id)
			},
			reserveCapacity,
			logger,
		)
		if err != nil {
			return nil, fmt.Errorf("batchstore: %w", err)
		}
	}

	minFeePriority, err := transaction.ParseFeePriority(o.TransactionFeePriorityMin)
	if err != nil {
		return nil, fmt.Errorf("transaction fee priority min: %w", err)
	}
	maxFeePriority, err := transaction.ParseFeePriority(o.TransactionFeePriorityMax)
	if err != nil {
		return nil, fmt.Errorf("transaction fee priority max: %w", err)
	}
	if minFeePriority == 0 {
		minFeePriority = transaction.FeePriorityLow
	}
	if maxFeePriority == 0 {
		maxFeePriority = transaction.FeePriorityAggressive
	}
	if minFeePriority > maxFeePriority {
		return nil, fmt.Errorf("transaction fee priority min %q is above max %q", transaction.FeePriorityName(minFeePriority), transaction.FeePriorityName(maxFeePriority))
	}
	if err = transaction.ValidateFeeCapBounds(o.TransactionMinFeeCap, o.TransactionMaxFeeCap); err != nil {
		return nil, err
	}

	chainBackend, overlayEthAddress, chainID, transactionMonitor, transactionService, chainRefusal, err := InitChain(
		ctx,
		logger,
		stateStore,
		AcceptedChains{
			Profile:       o.ChainID,
			Persisted:     persistedChain.ChainID,
			NetworkPreset: chainprofile.NetworkChainID(networkID),
		},
		signer,
		o.BlockTime,
		chainEnabled,
		o.MinimumGasTipCap,
		o.GasLimitFallback,
		BlockchainRPCConfig{
			Endpoints:   o.BlockchainRpcEndpoints,
			DialTimeout: o.BlockchainRpcDialTimeout,
			TLSTimeout:  o.BlockchainRpcTLSTimeout,
			IdleTimeout: o.BlockchainRpcIdleTimeout,
			Keepalive:   o.BlockchainRpcKeepalive,
		},
		o.BlockSyncInterval,
		o.FeeHistoryBlockCount,
		transaction.WithResetNonceFloor(o.TransactionResetNonceFloor),
		transaction.WithFeeCapBounds(o.TransactionMinFeeCap, o.TransactionMaxFeeCap),
	)
	if errors.Is(err, ErrWrongNetwork) || chainRefusal != nil {
		checkFailures.Fail(chaincheck.ChainID)
		startChecks.refuse(chaincheck.ChainID)
	}
	if err != nil {
		return nil, fmt.Errorf("init chain: %w", err)
	}
	if chainRefusal != nil {
		pending = errors.Join(pending, chainRefusal)
	}
	if chainEnabled && chainRefusal == nil {
		startChecks.pass(chaincheck.ChainID)
	}

	logger.Info("using chain with network", "chain_id", chainID, "network_id", networkID)

	chainCfg, knownChain := profile.ChainConfig(chainID)
	// the contract version lists (#946); a malformed list refuses the
	// start, after the early reveal like every start refusal
	pending = errors.Join(pending, validateContractVersions(chainCfg))
	// how a single redistribution address applies to the list, logged
	// once here, not in every ChainConfig call (#947); an address that is
	// a later version's is a warning (#948)
	for _, n := range profile.VersionNotices(chainID) {
		n.Log(logger)
	}
	if chainEnabled && profile.ChainID == chainprofile.FromEndpoint && !knownChain {
		logger.Warning("no chain profile preset describes this chain; using the built-in contract ABI set",
			"chain_id", chainID, "abi", chainprofile.ABIV094)
	}

	b.ethClientCloser = chainBackend.Close

	blockTime := blockTimeFunc(chainBackend, o.BlockTime, o.BlockTimeSet)
	go watchBlockTime(ctx, logger, chainBackend, o.BlockTime, o.BlockTimeSet, profile.BlockTime.DriftWarning)
	b.transactionCloser = transactionService
	b.transactionMonitorCloser = transactionMonitor

	// Compute gas limit for contract transactions: when TrxDebugMode is enabled,
	// gas estimation is skipped and DefaultGasLimit is used for all contract calls.
	var contractGasLimit uint64
	if o.TrxDebugMode {
		contractGasLimit = transaction.DefaultGasLimit
	}

	// The storage-lottery state and its Revealer are built as soon as the
	// chain client, the transaction service and the state store exist: a
	// reveal pending from before a restart is sent before the chain sync
	// wait, the store open and the postage catch-up, and a stop from here
	// on waits for it (#725).
	var (
		redistributionContracts redistribution.Contracts
		revealer                *storageincentives.Revealer
		roundTracker            *storageincentives.RoundTracker
		joinEarlyDrain          *storageincentives.Revealer
		blockOrder              *storageincentives.BlockOrder
		// owedReveal is the reveal the lottery owes with the last block
		// of its reveal phase; nil without the lottery. The staking
		// selection reads it (#1025).
		owedReveal func() (round, firstBlock, lastRevealBlock uint64, ok bool)
	)
	runsLottery := o.FullNodeMode && !o.BootnodeMode && o.EnableStorageIncentives
	pending = withLotteryRefusal(pending, o.ChainProfileLotteryRefusal, runsLottery)
	clearHighestHeadOnResync(logger, stateStore, o.Resync)
	if runsLottery {
		// the token service comes after the chain sync wait; the agent
		// sets it on the state
		redistributionState, err := newLotteryState(logger, overlayEthAddress, stateStore, transactionService, chainID, chainBackend)
		if err != nil {
			return nil, fmt.Errorf("storage incentives state: %w", err)
		}
		owedRound, owed := redistributionState.OwedRound()
		plan := planLottery(lotteryInputs{
			pending:       pending,
			profile:       *profile,
			fallback:      o.ChainProfileFallback,
			chainID:       chainID,
			persisted:     persistedChain,
			havePersisted: havePersistedChain,
			owedRound:     owedRound,
			owedLength:    redistributionState.StoredRoundLength(owedRound),
			owed:          owed,
		})
		pending = plan.refusal
		// one contract per listed version; a call goes to the contract of
		// the round it belongs to, a reveal to the contract its commit went
		// to (#947)
		versionedContracts, err := redistribution.NewVersioned(plan.versions, func(addr common.Address, contractABI abi.ABI) redistribution.Contract {
			return redistribution.New(swarmAddress, overlayEthAddress, logger, transactionService, addr, contractABI, contractGasLimit)
		})
		if err != nil {
			return nil, fmt.Errorf("redistribution contracts: %w", err)
		}
		redistributionContracts = versionedContracts
		// a transaction to any listed contract is a lottery transaction,
		// never cancelled automatically (#819, #947)
		transactionService.SetLotteryContracts(redistributionContracts.Addresses()...)

		revealer = storageincentives.NewRevealer(redistributionState, redistributionContracts, transactionService, chainBackend, blockTime, plan.roundLength, logger)
		revealer.SetStepBlockTime(stepBlockTimeFunc(chainBackend, o.BlockTime, o.BlockTimeSet))
		revealer.SetStartupRoundLength(plan.startupLength)
		revealer.SetChain(plan.persist)
		revealer.SetCancelAtRemainingBlocks(profile.StorageIncentives.CancelAtRemainingBlocks)
		revealer.SetFirstBlockReveal(o.FirstBlockReveal)
		// the round reads go to the version of the round of the block
		// read under the round schedule, with epoch 0's length from the
		// tracker, or the startup length while it is not known (#947,
		// #1026)
		versionAt := func(block uint64) int {
			sched := config.OneEpoch(plan.startupLength)
			if roundTracker != nil {
				sched = roundTracker.Schedule()
				if sched.Length(0) == 0 {
					sched = sched.WithLength0(plan.startupLength)
				}
			}
			return config.VersionIndexAt(plan.versions, sched, block)
		}
		owedReveal = owedRevealOf(redistributionState.OwedRound, redistributionState.StoredRoundLength, func() uint64 {
			if roundTracker != nil && roundTracker.Schedule().Length(0) != 0 {
				return roundTracker.Schedule().Length(0)
			}
			return plan.startupLength
		})
		roundReader := redistribution.NewVersionedRoundReader(transactionService, redistribution.RoundReaderVersionsOf(redistributionContracts), versionAt, profile.Contracts.StoragePriceOracle)
		roundTracker = newRoundTracker(logger, profile.StorageIncentives, plan.roundLength, chainBackend, blockTime, o.BlockSyncInterval, revealer,
			roundReader, checkFailures, plan.versions)
		revealer.UseRoundTracker(roundTracker)
		// kept for GET /chain (#916)
		blockOrder = storageincentives.NewBlockOrder(storageincentives.BlockOrderOptions{
			Store:     stateStore,
			BlockTime: blockTime,
			Length:    roundTracker.Length,
			Schedule:  roundTracker.Schedule,
			Logger:    logger,
			Failures:  checkFailures,
		})
		revealer.UseBlockOrder(blockOrder)
		if plan.startEarlyReveal {
			b.startRevealer(revealer, o.StopWaitForReveal)
			// a reveal owed in the join-early state of v0.1.6-rc.2 (#1008):
			// sent here, next to the main early reveal, before any
			// refusal is raised; the lane's rounds were committed with
			// the startup length
			drain, drainRefusal, drainErr := b.startJoinEarlyDrain(storageincentives.JoinEarlyDrainInputs{
				Main:        revealer,
				Contracts:   redistributionContracts,
				ChainID:     chainID,
				RoundLength: plan.startupLength,
				Logger:      logger,
			}, blockTime)
			joinEarlyDrain = drain
			pending = errors.Join(pending, drainRefusal, drainErr)
		} else {
			revealer = nil
		}

		// Checks 4 and 6 at start (spec section 5.3), after the early
		// reveal has started, as every start refusal: a stated length must
		// agree with the contract's round at a real head. Skipped when the
		// start is refused already.
		if pending == nil && !profile.StorageIncentives.Auto {
			cctx, cancel := context.WithTimeout(ctx, 30*time.Second+4*blockTime())
			pending = roundTracker.CheckAtStart(cctx)
			cancel()
			if src, _ := roundTracker.Source(); src == storageincentives.RoundSourceStated {
				startChecks.pass(chaincheck.RoundLength, chaincheck.BlockNumber)
			} else if pending == nil {
				startChecks.unread(chaincheck.RoundLength, chaincheck.BlockNumber)
			} else {
				// CheckAtStart refuses only on the contract's round
				// (check 4, counted as round-length); this refusal is
				// raised below, before the API exists, so GET /chain
				// never shows it, and it is recorded only to keep the
				// report complete (#916)
				startChecks.refuse(chaincheck.RoundLength)
			}
		}
	}

	// A refused start is raised here, after the early reveal has started;
	// the build error's shutdown waits for the reveal. The wait is bounded
	// with at least the network's default block time, since the configured
	// one may be what was refused (spec section 12).
	if pending != nil {
		if revealer != nil {
			setMinWaitBlockTime(revealer, joinEarlyDrain, max(o.BlockTime, chainprofile.NetworkBlockTime(networkID)))
		}
		return nil, pending
	}

	var beeNodeMode api.BeeNodeMode
	switch {
	case o.FullNodeMode:
		beeNodeMode = api.FullMode
	case chainEnabled:
		beeNodeMode = api.LightMode
	default:
		beeNodeMode = api.UltraLightMode
	}

	// Create api.Probe in healthy state and switch to ready state after all components have been constructed
	probe := api.NewProbe()
	probe.SetHealthy(api.ProbeStatusOK)
	defer func(probe *api.Probe) {
		if err != nil {
			probe.SetHealthy(api.ProbeStatusNOK)
		} else {
			probe.SetReady(api.ProbeStatusOK)
		}
	}(probe)

	stamperStore, wasDirty, err := InitStamperStore(logger, o.DataDir, stateStore)
	if err != nil {
		return nil, fmt.Errorf("failed to initialize stamper store: %w", err)
	}
	b.stamperStoreCloser = stamperStore

	var apiService *api.Service

	if o.APIAddr != "" {
		if o.MutexProfile {
			_ = runtime.SetMutexProfileFraction(1)
		}
		if o.BlockProfile {
			runtime.SetBlockProfileRate(1)
		}

		apiListener, err := (&net.ListenConfig{}).Listen(ctx, "tcp", o.APIAddr)
		if err != nil {
			return nil, fmt.Errorf("api listener: %w", err)
		}

		apiService = api.New(
			*publicKey,
			pssPrivateKey.PublicKey,
			overlayEthAddress,
			o.WhitelistedWithdrawalAddress,
			logger,
			transactionService,
			batchStore,
			beeNodeMode,
			o.ChequebookEnable,
			o.SwapEnable,
			chainBackend,
			o.CORSAllowedOrigins,
			stamperStore,
		)

		apiService.Mount()
		apiService.SetMinFeePriority(minFeePriority)
		apiService.SetMaxFeePriority(maxFeePriority)
		apiService.SetProbe(probe)
		apiService.SetIsWarmingUp(true)
		apiService.SetSwarmAddress(&swarmAddress)

		apiServer := &http.Server{
			IdleTimeout:       30 * time.Second,
			ReadHeaderTimeout: 3 * time.Second,
			Handler:           apiService,
			ErrorLog:          stdlog.New(b.errorLogWriter, "", 0),
		}

		go func() {
			logger.Info("starting debug & api server", "address", apiListener.Addr())

			if err := apiServer.Serve(apiListener); err != nil && !errors.Is(err, http.ErrServerClosed) {
				logger.Debug("debug & api server failed to start", "error", err)
				logger.Error(nil, "debug & api server failed to start")
			}
		}()

		b.apiServer = apiServer
		b.apiCloser = apiServer
	}

	// GET /chain answers from here on, before the chain sync wait and the
	// start checks, whose outcomes it shows as they run (#916). The view
	// only reads values the node holds.
	chainInfo := &chainView{
		networkID:         networkID,
		chainID:           chainID,
		profile:           *profile,
		chainCfg:          chainCfg,
		backend:           chainBackend,
		configured:        o.BlockTime,
		explicit:          o.BlockTimeSet,
		confirmationDepth: o.PostageConfirmationDepth,
		rounds:            roundTracker,
		blockOrder:        blockOrder,
		revealer:          revealer,
		failures:          checkFailures,
		report:            &startChecks,
	}
	if apiService != nil {
		apiService.SetChainInfo(chainInfo)
	}

	if chainEnabled {
		// Sync the with the given Ethereum backend:
		isSynced, _, err := transaction.IsSynced(ctx, chainBackend, maxDelay)
		if err != nil {
			return nil, fmt.Errorf("is synced: %w", err)
		}
		if !isSynced {
			logger.Info("waiting to sync with the blockchain backend")

			err := transaction.WaitSynced(ctx, logger, chainBackend, maxDelay)
			if err != nil {
				return nil, fmt.Errorf("waiting backend sync: %w", err)
			}
		}
	}

	// Checks 9, 12, 2 and 3 at start (spec section 12). They run after the
	// early reveal has started, as every start refusal, and after the wait
	// for a syncing endpoint, so that a head still below the EIP-1559 fork
	// or the contracts' deployment is not taken for a wrong profile. A
	// refusal goes through the build error's shutdown, which waits for an
	// owed reveal, bounded as above.
	// what the start checks found about each contract set's links, which
	// the staking selection and the agent's gate read (#1025)
	var startLinks chaincheck.Result
	if chainEnabled {
		cctx, cancel := context.WithTimeout(ctx, startChecksTimeout)
		res, err := runStartChecks(cctx, logger, chainBackend, chainCfg, *profile, o.BlockTime, o.BlockTimeSet, runsLottery, startCheckRoundLength(roundTracker, persistedChain, havePersistedChain), checkFailures, &startChecks)
		cancel()
		startChecks.add(res)
		startLinks = res
		if err != nil {
			if revealer != nil {
				setMinWaitBlockTime(revealer, joinEarlyDrain, refusalWaitBlockTime(o.BlockTime, chainprofile.NetworkBlockTime(networkID), res.MeasuredBlockTime))
			}
			return nil, err
		}
	}

	bzzTokenAddress := chainCfg.TokenContractAddress

	if chainEnabled {
		if bzzTokenAddress == (common.Address{}) {
			return nil, errors.New("no known bzz token address for this network; provide --bzz-token-address")
		}
		logger.Info("using bzz token address", "address", bzzTokenAddress)
		erc20Service = erc20.New(transactionService, bzzTokenAddress)
	}

	if o.SwapEnable {
		chequebookFactory, err := InitChequebookFactory(logger, chainBackend, chainID, transactionService, swapAddressSetting(o.SwapFactoryAddress, chainCfg.CurrentFactoryAddress, chainID, func(c config.ChainConfig) common.Address { return c.CurrentFactoryAddress }))
		if err != nil {
			return nil, fmt.Errorf("init chequebook factory: %w", err)
		}

		if o.ChequebookEnable {
			chequebookService, err = InitChequebookService(
				ctx,
				logger,
				stateStore,
				signer,
				chainID,
				chainBackend,
				overlayEthAddress,
				transactionService,
				chequebookFactory,
				o.SwapInitialDeposit,
				erc20Service,
				o.BlockTime,
			)
			if err != nil {
				return nil, fmt.Errorf("init chequebook service: %w", err)
			}
		}

		chequeStore, cashoutService = initChequeStoreCashout(
			stateStore,
			chequebookFactory,
			chainID,
			overlayEthAddress,
			transactionService,
		)
	}

	lightNodes := lightnode.NewContainer(swarmAddress)

	bootnodes := make([]ma.Multiaddr, 0, len(o.Bootnodes))

	for _, a := range o.Bootnodes {
		addr, err := ma.NewMultiaddr(a)
		if err != nil {
			logger.Debug("create bootnode multiaddress from string failed", "string", a, "error", err)
			logger.Warning("create bootnode multiaddress from string failed", "string", a)
			continue
		}

		bootnodes = append(bootnodes, addr)
	}

	// Perform checks related to payment threshold calculations here to not duplicate
	// the checks in bootstrap process
	paymentThreshold, ok := new(big.Int).SetString(o.PaymentThreshold, 10)
	if !ok {
		return nil, fmt.Errorf("invalid payment threshold: %s", paymentThreshold)
	}

	if paymentThreshold.Cmp(big.NewInt(minPaymentThreshold)) < 0 {
		return nil, fmt.Errorf("payment threshold below minimum generally accepted value, need at least %d", minPaymentThreshold)
	}

	if paymentThreshold.Cmp(big.NewInt(maxPaymentThreshold)) > 0 {
		return nil, fmt.Errorf("payment threshold above maximum generally accepted value, needs to be reduced to at most %d", maxPaymentThreshold)
	}

	if o.PaymentTolerance < 0 {
		return nil, fmt.Errorf("invalid payment tolerance: %d", o.PaymentTolerance)
	}

	if o.PaymentEarly > 100 || o.PaymentEarly < 0 {
		return nil, fmt.Errorf("invalid payment early: %d", o.PaymentEarly)
	}

	detector, err := stabilization.NewDetector(stabilization.Config{
		PeriodDuration:             2 * time.Second,
		NumPeriodsForStabilization: 5,
		StabilizationFactor:        3,
		MinimumPeriods:             2,
		WarmupTime:                 warmupTime,
	})
	if err != nil {
		return nil, fmt.Errorf("rate stabilizer configuration failed: %w", err)
	}
	b.stabilizationDetector = detector

	detector.OnMonitoringStart = func(t time.Time) {
		logger.Info("node warmup check initiated. monitoring activity rate to determine readiness.", "startTime", t)
	}

	warmupMeasurement := func(t time.Time, totalCount int) {
		warmupDuration := t.Sub(warmupStartTime).Seconds()
		logger.Info("node warmup complete. system is considered stable and ready.",
			"stabilizationTime", t,
			"totalMonitoredEvents", totalCount,
			"warmupDurationSeconds", warmupDuration)

		nodeMetrics.WarmupDuration.Observe(warmupDuration)
		pullSyncStartTime = t
	}
	detector.OnStabilized = warmupMeasurement

	detector.OnPeriodComplete = func(t time.Time, periodCount int, stDev float64) {
		logger.Debug("node warmup check: period complete.", "periodEndTime", t, "eventsInPeriod", periodCount, "rateStdDev", stDev)
	}

	var registry *prometheus.Registry

	if apiService != nil {
		registry = apiService.MetricsRegistry()
	}

	var (
		cbVerifier chequebook.Verifier
		cbRegistry *chequebook.Registry
	)
	if o.ChequebookVerification {
		minBalance, ok := new(big.Int).SetString(o.ChequebookMinBalance, 10)
		if !ok {
			return nil, fmt.Errorf("chequebook min balance %q cannot be parsed as base-10 integer", o.ChequebookMinBalance)
		}
		cbRegistry = chequebook.NewRegistry()
		var err error
		cbVerifier, err = chequebook.NewVerifier(transactionService, chainBackend, cbRegistry, chequebook.VerifierConfig{
			AcceptedBytecodeHashes: chainCfg.AcceptedChequebookBytecodeHashes,
			MinBalance:             minBalance,
		})
		if err != nil {
			return nil, fmt.Errorf("new chequebook verifier: %w", err)
		}
	}

	libp2pOpts := libp2p.Options{
		PrivateKey:                  libp2pPrivateKey,
		NATAddr:                     o.NATAddr,
		NATWSSAddr:                  o.NATWSSAddr,
		EnableWS:                    o.EnableWS,
		EnableWSS:                   o.EnableWSS,
		WSSAddr:                     o.WSSAddr,
		AutoTLSStorageDir:           o.AutoTLSStorageDir,
		AutoTLSDomain:               o.AutoTLSDomain,
		AutoTLSRegistrationEndpoint: o.AutoTLSRegistrationEndpoint,
		AutoTLSCAEndpoint:           o.AutoTLSCAEndpoint,
		WelcomeMessage:              o.WelcomeMessage,
		FullNode:                    o.FullNodeMode,
		LightNodeLimit:              o.LightNodeLimit,
		BootnodeMode:                o.BootnodeMode,
		UltraLightNodeLimit:         o.UltraLightNodeLimit,
		MaxConnectionsPerIP:         o.P2PMaxConnectionsPerIP,
		ConnectionRatePerIP:         o.P2PConnectionRatePerIP,
		ConnectionBurstPerIP:        o.P2PConnectionBurstPerIP,
		InboundConnectionRate:       o.P2PInboundConnectionRate,
		InboundConnectionBurst:      o.P2PInboundConnectionBurst,
		InboundConnectionLimitSet:   o.P2PInboundConnectionLimitSet,
		StreamLimits:                o.P2PStreamLimits,
		Nonce:                       nonce,
		AllowPrivateCIDRs:           o.AllowPrivateCIDRs,
		Registry:                    registry,
		ChequebookVerifier:          cbVerifier,
	}
	if cbRegistry != nil {
		libp2pOpts.ChequebookStorer = cbRegistry
	}
	p2ps, err := libp2p.New(ctx, signer, networkID, swarmAddress, addr, addressbook, stateStore, lightNodes, logger, tracer, libp2pOpts)
	if err != nil {
		return nil, fmt.Errorf("p2p service: %w", err)
	}

	apiService.SetP2P(p2ps)

	b.p2pService = p2ps
	b.p2pHalter = p2ps

	// Publish the local chequebook so handshake records carry it.
	// noOpChequebookService returns the zero address — meaning "absent" by
	// construction, so no conditional is needed here.
	p2ps.SetChequebookAddress(chequebookService.Address())

	post, err := postage.NewService(logger, stamperStore, batchStore, chainID, wasDirty)
	if err != nil {
		return nil, fmt.Errorf("postage service: %w", err)
	}
	b.postageServiceCloser = post
	batchStore.SetBatchExpiryHandler(post)

	var (
		postageStampContractService postagecontract.Interface
		batchSvc                    postage.EventUpdater
		eventListener               postage.Listener
	)

	postageStampContractAddress, postageSyncStart := chainCfg.PostageStampAddress, chainCfg.PostageStampStartBlock
	if postageStampContractAddress == (common.Address{}) {
		return nil, errors.New("no known postage stamp addresses for this network")
	}

	postageStampContractABI := abiutil.MustParseABI(chainCfg.PostageStampABI)

	postageStampContractService = postagecontract.New(
		overlayEthAddress,
		postageStampContractAddress,
		postageStampContractABI,
		bzzTokenAddress,
		transactionService,
		post,
		batchStore,
		chainEnabled,
		contractGasLimit,
	)

	eventListener = listener.New(b.syncingStopped, logger, chainBackend, postageStampContractAddress, postageStampContractABI, blockTime, o.PostageConfirmationDepth, postageSyncingStallingTimeout, postageSyncingBackoffTimeout, listener.WithStallShutdown(o.PostageStallShutdown), listener.WithBlockPage(o.PostageSyncBlockRange), listener.WithMinBlockPage(profile.Postage.LogPageMin), listener.WithCheckFailures(checkFailures))
	b.listenerCloser = eventListener

	// Construct protocols.
	pingPong := pingpong.New(p2ps, logger, tracer)

	if err = p2ps.AddProtocol(pingPong.Protocol()); err != nil {
		return nil, fmt.Errorf("pingpong service: %w", err)
	}

	hiveOpts := hive.Options{
		BootnodeMode:       o.BootnodeMode,
		AllowPrivateCIDRs:  o.AllowPrivateCIDRs,
		ChequebookVerifier: cbVerifier,
	}
	if cbRegistry != nil {
		hiveOpts.ChequebookStorer = cbRegistry
	}
	hive := hive.New(p2ps, addressbook, networkID, swarmAddress, logger, hiveOpts)

	if err = p2ps.AddProtocol(hive.Protocol()); err != nil {
		return nil, fmt.Errorf("hive service: %w", err)
	}
	b.hiveCloser = hive

	var swapService *swap.Service

	kad, err := kademlia.New(swarmAddress, addressbook, hive, p2ps, detector, logger,
		kademlia.Options{
			Bootnodes:    bootnodes,
			BootnodeMode: o.BootnodeMode,
			StaticNodes:  o.StaticNodes,
			DataDir:      o.DataDir,
			// Nil leaves kademlia on its own defaults, so an operator who says
			// nothing gets exactly what they got before.
			SaturationPeers:     optionalInt(o.KademliaSaturationPeers),
			OverSaturationPeers: optionalInt(o.KademliaOverSaturationPeers),
		})
	if err != nil {
		return nil, fmt.Errorf("unable to create kademlia: %w", err)
	}
	b.topologyCloser = kad
	b.topologyHalter = kad
	hive.SetAddPeersHandler(kad.AddPeers)
	p2ps.SetPickyNotifier(kad)

	var path string

	if o.DataDir != "" {
		logger.Info("using datadir", "path", o.DataDir)
		path = filepath.Join(o.DataDir, ioutil.DataPathLocalstore)
	}

	lo := &storer.Options{
		Address:                   swarmAddress,
		CacheCapacity:             o.CacheCapacity,
		StorageEngine:             o.StorageEngine,
		LdbOpenFilesLimit:         o.DBOpenFilesLimit,
		LdbBlockCacheCapacity:     o.DBBlockCacheCapacity,
		LdbWriteBufferSize:        o.DBWriteBufferSize,
		LdbDisableSeeksCompaction: o.DBDisableSeeksCompaction,
		LdbCompactionL0Trigger:    o.DBCompactionL0Trigger,
		LdbWriteSlowdownTrigger:   o.DBWriteSlowdownTrigger,
		LdbWritePauseTrigger:      o.DBWritePauseTrigger,
		Batchstore:                batchStore,
		StateStore:                stateStore,
		RadiusSetter:              kad,
		StartupStabilizer:         detector,
		Logger:                    logger,
		Tracer:                    tracer,
		CacheMinEvictCount:        cacheMinEvictCount,
		MinimumStorageRadius:      o.MinimumStorageRadius,
		SamplerReadConcurrency:    o.SamplerReadConcurrency,
		SamplerSortWindow:         o.SamplerSortWindow,
		ReserveHasConcurrency:     o.ReserveHasConcurrency,
		ReserveEvictionRate:       o.ReserveEvictionRate,
		LocalIngestLimit:          o.LocalIngestLimit,
	}
	if o.LocalIngestEnable && o.LocalIngestLimit == 0 {
		logger.Warning("local-ingest-enable is on with local-ingest-limit 0, so nothing bounds how much disk an ingest can take")
	}
	if lo.SamplerReadConcurrency <= 0 {
		lo.SamplerReadConcurrency = storer.DefaultSamplerReadConcurrency()
	}

	if o.FullNodeMode && !o.BootnodeMode {
		// configure reserve only for full node
		lo.ReserveCapacity = reserveCapacity
		lo.ReserveWakeUpDuration = DefaultReserveWakeUpDuration
		lo.RadiusDecreaseSettle = puller.DefaultHistRateWindow
		if o.ReserveWakeUpDuration > 0 {
			lo.ReserveWakeUpDuration = o.ReserveWakeUpDuration
		}
		lo.ReserveBatchSweepInterval = o.ReserveBatchSweepInterval
		lo.ReserveMinEvictCount = reserveMinEvictCount
		lo.RadiusSetter = kad
		lo.ReserveCapacityDoubling = o.ReserveCapacityDoubling
	}

	localStore, err := storer.New(ctx, path, lo)
	if err != nil {
		return nil, fmt.Errorf("localstore: %w", err)
	}
	b.localstoreCloser = localStore
	evictFn = func(id []byte) error { return localStore.EvictBatch(context.Background(), id) }

	if resetReserve {
		logger.Warning("resetting the reserve")
		err := localStore.ResetReserve(ctx)
		if err != nil {
			return nil, fmt.Errorf("reset reserve: %w", err)
		}
	}

	actLogic := accesscontrol.NewLogic(session)
	accesscontrol := accesscontrol.NewController(actLogic)
	b.accesscontrolCloser = accesscontrol

	var (
		syncErr    atomic.Value
		syncStatus atomic.Value

		syncStatusFn = func() (isDone bool, err error) {
			iErr := syncErr.Load()
			if iErr != nil {
				err = iErr.(error)
			}
			isDone = syncStatus.Load() != nil
			return isDone, err
		}
	)

	var batchSnapshot *batchservice.Snapshot
	snapshotSource, skipReason := chooseSnapshotSource(o.PostageSnapshotFile, o.SkipPostageSnapshot, batchStoreExists, rebuildBatchStore, networkID, beeNodeMode)
	if skipReason != "" {
		logger.Warning("postage snapshot file will not be used", "path", o.PostageSnapshotFile, "reason", skipReason)
	}
	if snapshotSource != nil {
		snap, info, err := snapshot.Load(logger, snapshotSource, snapshot.Config{
			Contract:        postageStampContractAddress,
			ABI:             postageStampContractABI,
			StartBlock:      postageSyncStart,
			BlockTime:       o.BlockTime,
			StallingTimeout: postageSyncingStallingTimeout,
			BackoffTimeout:  postageSyncingBackoffTimeout,
		})
		switch {
		case err != nil && o.PostageSnapshotFile != "":
			// The operator asked for this file explicitly, so do not start without it.
			return nil, fmt.Errorf("postage snapshot file %q: %w", o.PostageSnapshotFile, err)
		case err != nil:
			// A corrupt embedded snapshot is not fatal: rebuild from the chain instead.
			logger.Error(err, "postage snapshot unavailable, syncing from chain instead")
		default:
			batchSnapshot = snap
			logger.Info("using postage snapshot", "source", snapshotSource.Name(), "path", o.PostageSnapshotFile, "log_count", info.LogCount, "max_block", info.MaxBlock)
		}
	}

	var snapshotLoaded bool
	batchSvc, snapshotLoaded, err = batchservice.New(ctx, stateStore, batchStore, logger, eventListener, overlayEthAddress.Bytes(), post, sha3.New256, batchSnapshot, o.Resync)
	if err != nil {
		return nil, fmt.Errorf("init batch service: %w", err)
	}
	if batchSnapshot != nil && o.PostageSnapshotFile != "" && !snapshotLoaded {
		// The replay failed and the batch service fell back to the chain, but the
		// operator asked for this file explicitly, so do not start without it.
		return nil, fmt.Errorf("postage snapshot file %q: replay failed", o.PostageSnapshotFile)
	}
	chainInfo.setSnapshotUsed(snapshotLoaded)
	if snapshotLoaded {
		// The snapshot rebuilt the store up to its block height, so the node can
		// already serve postage requests while the remaining gap syncs live.
		syncStatus.Store(true)
	}

	if batchSvc != nil && chainEnabled {
		logger.Info("waiting to sync postage contract data, this may take a while... more info available in Debug loglevel")

		paused, err := postageStampContractService.Paused(ctx)
		if err != nil {
			logger.Error(err, "Error checking postage contract is paused")
		}

		if paused {
			// The same sentinel as a pause seen at runtime, so both stop
			// with the same exit status (#583).
			return nil, fmt.Errorf("check postage contract: %w", listener.ErrPostagePaused)
		}

		// Refuse to start if the last-synced postage block sits ahead of the
		// block number reported by the backend. The persisted state was
		// advanced from earlier RPC responses, so a persistent gap means the
		// configured blockchain-rpc-endpoint is now returning data for a
		// different chain than it was previously (a misrouted public RPC, a
		// changed endpoint, or a load-balancer serving the wrong backend).
		// Probe a few times with a short backoff so a single bad response
		// (transient RPC blip, brief failover) does not lock the node out.
		// Without this guard the postage listener loop would spin until the
		// 10-minute stalling timeout fires, surfacing as /stamps returning
		// 503 "syncing in progress" the whole time (issue #4941).
		if cs := batchStore.GetChainState(); cs.Block > 0 {
			var (
				blockHeight uint64
				blockErr    error
			)
			for range startupBlockHeightChecks {
				blockHeight, blockErr = chainBackend.BlockNumber(ctx)
				if blockErr != nil || blockHeight >= cs.Block {
					break
				}
				select {
				case <-time.After(startupBlockHeightBackoff):
				case <-ctx.Done():
					return nil, ctx.Err()
				}
			}
			switch {
			case blockErr != nil:
				logger.Warning("could not verify block height against stored chainstate", "error", blockErr)
				startChecks.unread(chaincheck.BlockContinuity)
			case cs.Block > blockHeight:
				checkFailures.Fail(chaincheck.BlockContinuity)
				startChecks.refuse(chaincheck.BlockContinuity)
				return nil, postageAheadOfHeadError(blockHeight, startupBlockHeightChecks, cs.Block)
			default:
				startChecks.pass(chaincheck.BlockContinuity)
			}
		}

		if o.FullNodeMode {
			err = batchSvc.Start(ctx, postageSyncStart)
			syncStatus.Store(true)
			if err != nil {
				syncErr.Store(err)
				return nil, fmt.Errorf("unable to start batch service: %w", err)
			}
		} else {
			go func() {
				logger.Info("started postage contract data sync in the background...")
				err := batchSvc.Start(ctx, postageSyncStart)
				syncStatus.Store(true)
				if errors.Is(err, context.Canceled) {
					// A stop, not a sync failure (#757).
					logger.Debug("postage contract data sync stopped", "error", err)
					return
				}
				if err != nil {
					syncErr.Store(err)
					logger.Error(err, "unable to sync batches")
					b.syncingStopped.SignalWithError(err) // trigger shutdown in start.go
				}
			}()
		}

	}

	minThreshold := big.NewInt(2 * refreshRate)
	maxThreshold := big.NewInt(24 * refreshRate)

	if !o.FullNodeMode {
		minThreshold = big.NewInt(2 * lightRefreshRate)
	}

	lightPaymentThreshold := new(big.Int).Div(paymentThreshold, big.NewInt(lightFactor))

	pricer := pricer.NewFixedPricer(swarmAddress, basePrice)

	if paymentThreshold.Cmp(minThreshold) < 0 {
		return nil, fmt.Errorf("payment threshold below minimum generally accepted value, need at least %s", minThreshold)
	}

	if paymentThreshold.Cmp(maxThreshold) > 0 {
		return nil, fmt.Errorf("payment threshold above maximum generally accepted value, needs to be reduced to at most %s", maxThreshold)
	}

	pricing := pricing.New(p2ps, logger, paymentThreshold, lightPaymentThreshold, minThreshold)

	if err = p2ps.AddProtocol(pricing.Protocol()); err != nil {
		return nil, fmt.Errorf("pricing service: %w", err)
	}

	addrs, err := p2ps.Addresses()
	if err != nil {
		return nil, fmt.Errorf("get server addresses: %w", err)
	}

	for _, addr := range addrs {
		logger.Debug("p2p address", "address", addr)
	}

	var enforcedRefreshRate *big.Int

	if o.FullNodeMode {
		enforcedRefreshRate = big.NewInt(refreshRate)
	} else {
		enforcedRefreshRate = big.NewInt(lightRefreshRate)
	}

	acc, err := accounting.NewAccounting(
		paymentThreshold,
		o.PaymentTolerance,
		o.PaymentEarly,
		logger,
		stateStore,
		pricing,
		new(big.Int).Set(enforcedRefreshRate),
		lightFactor,
		p2ps,
	)
	if err != nil {
		return nil, fmt.Errorf("accounting: %w", err)
	}
	b.accountingCloser = acc

	// wasp #359: how the refresh allowance is granted inside the first second
	// after a refreshment. Default step, which is current behavior.
	if err := applyAccrualMode(acc, o.RefreshAllowanceAccrual, logger); err != nil {
		return nil, err
	}

	// wasp #327: a larger payment threshold announced to a peer downloading
	// content this node announced. Off unless both settings are given, and
	// useless without providers-enable, which is also off by default.
	providerThreshold, providerBudget, err := providerCreditSettings(o, paymentThreshold)
	if err != nil {
		return nil, err
	}
	if providerThreshold.Sign() > 0 {
		acc.SetProviderCredit(providerThreshold, providerBudget)
		if !o.ProvidersEnable {
			logger.Warning("providers-payment-threshold is set but providers-enable is off, so no peer can ever be granted it")
		}
	}

	pseudosettleService := pseudosettle.New(p2ps, logger, stateStore, acc, new(big.Int).Set(enforcedRefreshRate), big.NewInt(lightRefreshRate), p2ps)
	if err = p2ps.AddProtocol(pseudosettleService.Protocol()); err != nil {
		return nil, fmt.Errorf("pseudosettle service: %w", err)
	}

	acc.SetRefreshFunc(pseudosettleService.Pay)

	if o.SwapEnable && chainEnabled {
		var priceOracle priceoracle.Service
		swapService, priceOracle, err = InitSwap(
			p2ps,
			logger,
			stateStore,
			networkID,
			overlayEthAddress,
			chequebookService,
			chequeStore,
			cashoutService,
			acc,
			swapAddressSetting(o.PriceOracleAddress, chainCfg.SwapPriceOracleAddress, chainID, func(c config.ChainConfig) common.Address { return c.SwapPriceOracleAddress }),
			chainID,
			transactionService,
		)
		if err != nil {
			return nil, fmt.Errorf("init swap service: %w", err)
		}
		b.priceOracleCloser = priceOracle

		if o.ChequebookEnable {
			acc.SetPayFunc(swapService.Pay)
		}
	}

	pricing.SetPaymentThresholdObserver(acc)

	pssService := pss.New(pssPrivateKey, logger)
	gsocService := gsoc.New(logger)
	b.pssCloser = pssService
	b.gsocCloser = gsocService

	bpsService := bps.New(p2ps, p2ps, o.BpsBroker, logger, bps.DefaultOptions)
	b.bpsCloser = bpsService
	if o.BpsBroker {
		if err = p2ps.AddProtocol(bpsService.Protocol()); err != nil {
			return nil, fmt.Errorf("bps protocol: %w", err)
		}
	}

	validStamp := postage.ValidStamp(batchStore)

	// metrics exposed on the status protocol
	statusMetricsRegistry := prometheus.NewRegistry()
	if localStore != nil {
		statusMetricsRegistry.MustRegister(localStore.StatusMetrics()...)
	}
	if p2ps != nil {
		statusMetricsRegistry.MustRegister(p2ps.StatusMetrics()...)
	}

	nodeStatus := status.NewService(logger, p2ps, kad, beeNodeMode.String(), batchStore, localStore, statusMetricsRegistry)
	if err = p2ps.AddProtocol(nodeStatus.Protocol()); err != nil {
		return nil, fmt.Errorf("status service: %w", err)
	}

	saludService := salud.New(nodeStatus, kad, localStore, logger, detector, api.FullMode.String(), salud.DefaultDurPercentile, salud.DefaultConnsPercentile)
	b.saludCloser = saludService

	rC, unsub := saludService.SubscribeNetworkStorageRadius()
	initialRadiusC := make(chan struct{})
	var networkR atomic.Uint32
	networkR.Store(uint32(swarm.MaxBins))

	go func() {
		for {
			select {
			case r := <-rC:
				prev := networkR.Load()
				networkR.Store(uint32(r))
				if prev == uint32(swarm.MaxBins) {
					close(initialRadiusC)
				}
				if !o.FullNodeMode { // light and ultra-light nodes do not have a reserve worker to set the radius.
					kad.SetStorageRadius(r)
				}
			case <-ctx.Done():
				unsub()
				return
			}
		}
	}()

	waitNetworkRFunc := func() (uint8, error) {
		if networkR.Load() == uint32(swarm.MaxBins) {
			select {
			case <-initialRadiusC:
			case <-ctx.Done():
				return 0, ctx.Err()
			}
		}

		local, network := localStore.StorageRadius(), uint8(networkR.Load())
		if local <= uint8(o.MinimumStorageRadius) {
			return max(network, uint8(o.MinimumStorageRadius)), nil
		} else {
			return local, nil
		}
	}

	pushSyncProtocol := pushsync.New(swarmAddress, networkID, nonce, p2ps, localStore, waitNetworkRFunc, kad, o.FullNodeMode && !o.BootnodeMode, pssService.TryUnwrap, gsocService.Handle, validStamp, logger, acc, pricer, signer, tracer, detector, uint8(o.ReserveCapacityDoubling))
	pushSyncProtocol.SetRepeatFastPath(repeatFastPathBatches(o.PushsyncRepeatFastPath, batchStore))
	pushSyncProtocol.SetWidenOnWantSelf(o.PushsyncWidenOnWantSelf)
	pushSyncProtocol.SetWaitOnOverdraft(o.PushsyncWaitOnOverdraft)
	b.pushSyncCloser = pushSyncProtocol

	// set the pushSyncer in the PSS
	pssService.SetPushSyncer(pushSyncProtocol)

	networkRadiusKnown := func() bool { return networkR.Load() != uint32(swarm.MaxBins) }
	retrieval := retrieval.New(swarmAddress, radiusWithoutWaiting(networkRadiusKnown, waitNetworkRFunc), localStore, p2ps, kad, logger, acc, pricer, tracer, o.RetrievalCaching)
	b.retrievalCloser = retrieval
	localStore.SetRetrievalService(retrieval)
	retrieval.SetProvidersEnabled(o.ProvidersEnable)
	if providerThreshold.Sign() > 0 {
		retrieval.SetProviderCreditor(acc)
	}

	statusMetricsRegistry.MustRegister(retrieval.StatusMetrics()...)

	pusherService := pusher.New(networkID, localStore, pushSyncProtocol, batchStore, logger, detector, pusher.DefaultRetryCount)
	b.pusherCloser = pusherService

	pusherService.AddFeed(localStore.PusherFeed())

	pullSyncProtocol := pullsync.New(p2ps, localStore, pssService.TryUnwrap, gsocService.Handle, validStamp, logger, pullsync.DefaultMaxPage, o.PullSyncMaxChunksPerSecond)
	b.pullSyncCloser = pullSyncProtocol

	// A full node keeps chunks of batches it has not seen yet while its batch
	// store is stale, so it keeps accepting and serving them (#583). Set
	// before the protocols are added, so no stream sees the field change.
	if o.FullNodeMode && !o.BootnodeMode {
		pushSyncProtocol.SetChunkHolder(localStore)
		pullSyncProtocol.SetChunkHolder(localStore)
	}

	retrieveProtocolSpec := retrieval.Protocol()
	pushSyncProtocolSpec := pushSyncProtocol.Protocol()
	pullSyncProtocolSpec := pullSyncProtocol.Protocol()

	if o.FullNodeMode && !o.BootnodeMode {
		logger.Info("starting in full mode")
	} else {
		if chainEnabled {
			logger.Info("starting in light mode")
		} else {
			logger.Info("starting in ultra-light mode")
		}
		p2p.WithBlocklistStreams(p2p.DefaultBlocklistTime, retrieveProtocolSpec)
		p2p.WithBlocklistStreams(p2p.DefaultBlocklistTime, pushSyncProtocolSpec)
		p2p.WithBlocklistStreams(p2p.DefaultBlocklistTime, pullSyncProtocolSpec)
	}

	if err = p2ps.AddProtocol(retrieveProtocolSpec); err != nil {
		return nil, fmt.Errorf("retrieval service: %w", err)
	}
	if err = p2ps.AddProtocol(pushSyncProtocolSpec); err != nil {
		return nil, fmt.Errorf("pushsync service: %w", err)
	}
	if err = p2ps.AddProtocol(pullSyncProtocolSpec); err != nil {
		return nil, fmt.Errorf("pullsync protocol: %w", err)
	}

	go func() {
		sub, unsubscribe := detector.Subscribe()
		defer unsubscribe()
		<-sub
		logger.Info("node warmup stabilization complete, updating API status")
		// apiService is nil when the API is disabled (empty --api-addr).
		if apiService != nil {
			apiService.SetIsWarmingUp(false)
		}
	}()

	// One staking client per listed version (#1025, the #914 spec,
	// section 2). A round uses the staking version of its contract set; a
	// stake request goes to the version the staking.Versions rules choose.
	// With one version, as on every preset, everything goes to version 0
	// and nothing extra is read, as before.
	stakingVersionList := chainCfg.StakingVersions
	contractSetLinks := newContractLinks(chainBackend, chainCfg, profile.Contracts.StoragePriceOracle, logger, checkFailures)
	contractSetLinks.seed(startLinks)
	// Check 7 (spec section 12): the overlay staked for the node's address
	// is read after the start-up overlay update below and again after each
	// stake change the node sends; only a node that plays asks it. Each
	// staking version has its own check.
	var overlayCheckOf func(config.ContractVersion) *chaincheck.OverlayCheck
	if chainEnabled && runsLottery {
		overlayCheckOf = func(v config.ContractVersion) *chaincheck.OverlayCheck {
			return chaincheck.NewOverlayCheck(chainBackend, v.Address, abiutil.MustParseABI(v.ABI), overlayEthAddress, swarmAddress.Bytes(), logger, checkFailures)
		}
	}
	stakingContracts, overlayChecks := stakingClients(stakingVersionList, func(v config.ContractVersion) staking.Contract {
		return staking.New(overlayEthAddress, v.Address, abiutil.MustParseABI(v.ABI), bzzTokenAddress, transactionService, common.BytesToHash(nonce), contractGasLimit, uint8(o.ReserveCapacityDoubling))
	}, overlayCheckOf)
	var compiledStaking []config.ContractVersion
	if compiled, known := config.GetByChainID(chainID); known {
		compiledStaking = compiled.StakingVersions
	}
	stakingSched := stakingSchedule(profile.StorageIncentives, chainCfg.RedistributionVersions, func() (config.Schedule, bool) {
		if roundTracker == nil {
			return config.Schedule{}, false
		}
		return roundTracker.Schedule(), true
	})
	stakingVersions, err := staking.NewVersions(staking.VersionsOptions{
		Versions:  stakingVersionList,
		Contracts: stakingContracts,
		Compiled:  compiledStaking,
		Linked:    contractSetLinks.stakingLinked,
		Head:      chainBackend.BlockNumber,
		Schedule:  stakingSched,
		Owed:      owedReveal,
	})
	if err != nil {
		return nil, fmt.Errorf("staking contracts: %w", err)
	}
	stakingContract := stakingContracts[0]

	// Discovery and recovery of stake left in retired staking contracts (issue
	// #256), and in the earlier versions of a staking list (#1025). The
	// catalog is seeded with the verified retired contracts, but
	// stake-recovery-on-startup is off by default, so nothing moves unless an
	// operator opts in (or calls the /stake/legacy endpoints).
	// See docs/experiments/stake-recovery.
	nativeBalanceFn := func(ctx context.Context) (*big.Int, error) {
		return chainBackend.BalanceAt(ctx, overlayEthAddress, nil)
	}
	legacyDeployments := append(config.LegacyStakingDeployments(chainID), config.ProfileStakingDeployments(chainID, stakingVersionList)...)
	legacyStakeService, err := staking.NewLegacyStakeService(overlayEthAddress, bzzTokenAddress, transactionService, contractGasLimit, legacyDeployments, stakingVersionList[0].ABI, stakingVersions, stateStore, chainID, nativeBalanceFn)
	if err != nil {
		return nil, fmt.Errorf("legacy stake service: %w", err)
	}
	if err := runStakeRecoveryOnStartup(o.StakeRecoveryOnStartup, chainEnabled, legacyStakeService, logger); err != nil {
		return nil, err
	}

	if chainEnabled {
		// the start-up overlay and height updates: on the current
		// round's version as before, and only under the #914 spec's
		// conditions on the next one (section 2.1)
		current, staked, err := startupStakeUpdates(ctx, logger, startupStakeInputs{
			versions:       stakingVersions,
			nonce:          common.BytesToHash(nonce),
			changedOverlay: changedOverlay,
			doubling:       uint8(o.ReserveCapacityDoubling),
		})
		if err != nil {
			return nil, err
		}
		if staked && len(overlayChecks) > 0 {
			startChecks.overlay(overlayChecks[current.Index].Check(ctx))
		}
		// one warning per round from 4 rounds before a staking switch
		// the node has no stake for
		go watchStakeSwitch(ctx, &stakeSwitchWarner{versions: stakingVersions, logger: logger}, blockTime)
	}
	startChecks.log(logger)

	var (
		pullerService *puller.Puller
		agent         *storageincentives.Agent
	)

	if o.FullNodeMode && !o.BootnodeMode {
		pullerService = puller.New(swarmAddress, stateStore, kad, localStore, pullSyncProtocol, p2ps, logger, puller.Options{
			MaxChunksPerSecond: o.PullerMaxChunksPerSecond,
			RecalcPeersDur:     o.PullerRecalcPeersDur,
			DumpDir:            o.DataDir,
		})
		b.pullerCloser = pullerService

		// While the batch store is stale the reserve worker does not lower the
		// storage radius (#583).
		if h, ok := eventListener.(postage.SyncHealth); ok {
			localStore.SetPostageSyncHealth(h)
		}
		// A doubled node does not lower its radius below its
		// neighbourhood's committed depth (#822).
		localStore.SetDepthReporter(saludService)
		// we pass an empty channel since startup synchronization is not needed for production code, only tests.
		localStore.StartReserveWorker(ctx, pullerService, waitNetworkRFunc, nil)
		nodeStatus.SetSync(pullerService)

		// measure full sync duration
		detector.OnStabilized = func(t time.Time, totalCount int) {
			warmupMeasurement(t, totalCount)

			reserveThreshold := reserveCapacity >> 1
			isFullySynced := func() bool {
				return syncedWithinThreshold(pullerService.SyncRate(), o.RedistributionSyncRateThreshold, o.ReserveCapacityDoubling) && saludService.IsHealthy() && localStore.ReserveSize() >= reserveThreshold
			}

			syncCheckTicker := time.NewTicker(2 * time.Second)
			go func() {
				defer syncCheckTicker.Stop()
				for {
					select {
					case <-ctx.Done():
						return
					case <-syncCheckTicker.C:
						synced := isFullySynced()
						logger.Debug("sync status check", "synced", synced, "reserveSize", localStore.ReserveSize(), "syncRate", pullerService.SyncRate())
						if synced {
							fullSyncTime := pullSyncStartTime.Sub(t)
							logger.Info("full sync done", "duration", fullSyncTime)
							nodeMetrics.FullSyncDuration.Observe(fullSyncTime.Minutes())
							syncCheckTicker.Stop()
							return
						}
					}
				}
			}()
		}

		if o.EnableStorageIncentives {
			isFullySynced := func() bool {
				reserveThreshold := reserveCapacity * 5 / 10
				logger.Debug("Sync status check evaluated", "stabilized", detector.IsStabilized())
				// Held chunks are not in the reserve yet, so a sample taken
				// before they are validated would miss them (#583).
				return localStore.ReserveSize() >= reserveThreshold && syncedWithinThreshold(pullerService.SyncRate(), o.RedistributionSyncRateThreshold, o.ReserveCapacityDoubling) && detector.IsStabilized() &&
					postageReadyForLottery(eventListener) && !localStore.HeldPending()
			}

			revealer.State().SetERC20Service(erc20Service)

			agent, err = storageincentives.New(
				swarmAddress,
				chainBackend,
				redistributionContracts,
				postageStampContractService,
				stakingVersions,
				localStore,
				isFullySynced,
				blockTime,
				roundTracker,
				revealer,
				batchStore,
				saludService,
				logger,
				o.ReserveProofMode,
				lotteryAgentOptions(joinEarlyDrain, *profile)...,
			)
			if err != nil {
				return nil, fmt.Errorf("storage incentives agent: %w", err)
			}
			if len(overlayChecks) > 0 {
				agent.UseOverlayCheck(&contractSetGate{cfg: chainCfg, schedule: roundTracker.Schedule, links: contractSetLinks, overlays: overlayChecks})
			}
			agent.SetSampleBudgetWarning(profile.StorageIncentives.SampleBudgetWarning)
			b.storageIncetivesCloser = agent
		}

	}
	multiResolver := multiresolver.NewMultiResolver(
		multiresolver.WithConnectionConfigs(o.ResolverConnectionCfgs),
		multiresolver.WithLogger(o.Logger),
		multiresolver.WithDefaultCIDResolver(),
	)
	b.resolverCloser = multiResolver

	feedFactory := factory.New(localStore.Download(true))
	steward := steward.New(localStore, retrieval, localStore.Cache())

	var providersAPI api.Providers
	// declared outside the block so its collectors can be registered below;
	// api.Providers does not carry Metrics()
	var providersService *providers.Service
	if o.ProvidersEnable {
		// assigned through a local so this does not write NewBee's named
		// return, which two deferred handlers act on
		svc, svcErr := newProvidersService(logger, networkID, swarmAddress, nonce, signer, localStore, retrieval, post, batchStore, stamperStore, p2ps, kad, addressbook, stateStore)
		if svcErr != nil {
			return nil, fmt.Errorf("content providers: %w", svcErr)
		}
		providersService = svc
		providersService.Start()
		b.providersCloser = providersService
		providersAPI = providersService
	}

	extraOpts := api.ExtraOptions{
		LocalIngestEnabled: o.LocalIngestEnable,

		Pingpong:        pingPong,
		TopologyDriver:  kad,
		LightNodes:      lightNodes,
		Accounting:      acc,
		Pseudosettle:    pseudosettleService,
		Swap:            swapService,
		Chequebook:      chequebookService,
		BlockTime:       o.BlockTime,
		BlockTimeFunc:   blockTime,
		Storer:          localStore,
		Resolver:        multiResolver,
		Pss:             pssService,
		Gsoc:            gsocService,
		Bps:             bpsService,
		FeedFactory:     feedFactory,
		Post:            post,
		AccessControl:   accesscontrol,
		PostageContract: postageStampContractService,
		Staking:         stakingContract,
		StakingVersions: stakingVersions,
		LegacyStake:     legacyStakeService,
		Steward:         steward,
		Providers:       providersAPI,
		SyncStatus:      syncStatusFn,
		PostageSyncHealth: func() postage.SyncHealth {
			if h, ok := eventListener.(postage.SyncHealth); ok {
				return h
			}
			return nil
		}(),
		NodeStatus:   nodeStatus,
		PinIntegrity: localStore.PinIntegrity(),
	}

	if o.APIAddr != "" {
		// register metrics from components
		apiService.MustRegisterMetrics(p2ps.Metrics()...)
		apiService.MustRegisterMetrics(bpsService.Metrics()...)
		apiService.MustRegisterMetrics(pingPong.Metrics()...)
		apiService.MustRegisterMetrics(acc.Metrics()...)
		apiService.MustRegisterMetrics(localStore.Metrics()...)
		apiService.MustRegisterMetrics(kad.Metrics()...)
		apiService.MustRegisterMetrics(saludService.Metrics()...)
		apiService.MustRegisterMetrics(stateStoreMetrics.Metrics()...)
		apiService.MustRegisterMetrics(getMetrics(nodeMetrics)...)
		apiService.MustRegisterMetrics(checkFailures.Metrics()...)

		if providersService != nil {
			apiService.MustRegisterMetrics(providersService.Metrics()...)
		}

		if pullerService != nil {
			apiService.MustRegisterMetrics(pullerService.Metrics()...)
		}

		if agent != nil {
			apiService.MustRegisterMetrics(agent.Metrics()...)
		}

		apiService.MustRegisterMetrics(pushSyncProtocol.Metrics()...)
		apiService.MustRegisterMetrics(pusherService.Metrics()...)
		apiService.MustRegisterMetrics(pullSyncProtocol.Metrics()...)
		apiService.MustRegisterMetrics(retrieval.Metrics()...)
		apiService.MustRegisterMetrics(lightNodes.Metrics()...)
		apiService.MustRegisterMetrics(hive.Metrics()...)
		apiService.MustRegisterMetrics(feedFactory.(metrics.Collector).Metrics()...)

		if bs, ok := batchStore.(metrics.Collector); ok {
			apiService.MustRegisterMetrics(bs.Metrics()...)
		}
		if ls, ok := eventListener.(metrics.Collector); ok {
			apiService.MustRegisterMetrics(ls.Metrics()...)
		}
		if pssServiceMetrics, ok := pssService.(metrics.Collector); ok {
			apiService.MustRegisterMetrics(pssServiceMetrics.Metrics()...)
		}
		// This also registers the RPC failover backend's metrics (#772); it
		// must not be registered again elsewhere (#779).
		if swapBackendMetrics, ok := chainBackend.(metrics.Collector); ok {
			apiService.MustRegisterMetrics(swapBackendMetrics.Metrics()...)
		}
		// The transaction service's watchdog metrics (#819), registered
		// once, here.
		if txMetrics, ok := transactionService.(metrics.Collector); ok {
			apiService.MustRegisterMetrics(txMetrics.Metrics()...)
		}

		if l, ok := logger.(metrics.Collector); ok {
			apiService.MustRegisterMetrics(l.Metrics()...)
		}
		apiService.MustRegisterMetrics(pseudosettleService.Metrics()...)
		if swapService != nil {
			apiService.MustRegisterMetrics(swapService.Metrics()...)
		}
		if chequeStoreMetrics, ok := chequeStore.(metrics.Collector); ok {
			apiService.MustRegisterMetrics(chequeStoreMetrics.Metrics()...)
		}
		if c, ok := chequebookService.(metrics.Collector); ok {
			apiService.MustRegisterMetrics(c.Metrics()...)
		}

		apiService.Configure(signer, tracer, api.Options{
			CORSAllowedOrigins: o.CORSAllowedOrigins,
			WsPingPeriod:       60 * time.Second,
		}, extraOpts, chainID, erc20Service)
		// Close needs what Configure sets up, so the service is only closed
		// on shutdown once it has been configured.
		b.apiServiceCloser = apiService

		apiService.EnableFullAPI()

		apiService.SetRedistributionAgent(agent)
		chainInfo.setAgent(agent)

		// api metrics are constructed on api.Service.Configure
		apiService.MustRegisterMetrics(apiService.Metrics()...)
		statusMetricsRegistry.MustRegister(apiService.StatusMetrics()...)
	}

	if err := kad.Start(ctx); err != nil {
		return nil, fmt.Errorf("start kademlia: %w", err)
	}

	if err := p2ps.Ready(); err != nil {
		return nil, fmt.Errorf("p2ps ready: %w", err)
	}

	return b, nil
}

// StopCause returns why the node stopped on its own, after SyncingStopped
// fired, or nil when it carried no cause (#583).
func (b *Bee) StopCause() error {
	return b.syncingStopped.Err()
}

func (b *Bee) SyncingStopped() chan struct{} {
	return b.syncingStopped.C
}

// namedCloser is a helper struct to associate a closer with its name.
type namedCloser struct {
	closer io.Closer
	name   string
}

// shutdownClosers returns the closers that Shutdown fans out over concurrently.
// Every service with a background worker to join on shutdown must appear here,
// otherwise its worker leaks when the node stops.
func (b *Bee) shutdownClosers() []namedCloser {
	closers := []namedCloser{
		{b.pssCloser, "pss"},
		{b.gsocCloser, "gsoc"},
		{b.bpsCloser, "bps"},
		{b.pusherCloser, "pusher"},
		{b.pullerCloser, "puller"},
		{b.accountingCloser, "accounting"},
		{b.pullSyncCloser, "pull sync"},
		{b.pushSyncCloser, "push sync"},
		{b.retrievalCloser, "retrieval"},
		{b.hiveCloser, "hive"},
		{b.saludCloser, "salud"},
	}
	// the providers service exists only when the setting is on
	if b.providersCloser != nil {
		closers = append(closers, namedCloser{b.providersCloser, "providers"})
	}
	return closers
}

// shutdownSteps are the steps of Shutdown. runShutdown runs them in their
// order, so the order is testable.
type shutdownSteps struct {
	refuseCommits func()                    // no new storage-lottery commit
	api           func()                    // API closers and server
	services      func()                    // shutdownClosers, in parallel
	p2p           func()                    // p2p and price oracle
	localstore    func()                    // runs alongside the reveal wait
	waitReveal    func(ctx context.Context) // a pending reveal
	chain         func()                    // revealer, transactions, chain client
	rest          func()                    // the remaining services
	stateStore    func()                    // last
	// progress writes the stop progress line until its channel is closed
	// (#1053); nil writes none.
	progress func(done <-chan struct{})
}

func runShutdown(ctx context.Context, s shutdownSteps) {
	if s.progress != nil {
		done := make(chan struct{})
		var reporter sync.WaitGroup
		reporter.Go(func() { s.progress(done) })
		defer reporter.Wait()
		defer close(done)
	}

	s.refuseCommits()
	s.api()
	s.services()
	s.p2p()

	// The reveal reads only the state store and memory, so the localstore
	// closes while it is awaited. The transaction service and its monitor,
	// the chain client, the signer and the state store stay open until the
	// wait ends.
	var wg sync.WaitGroup
	wg.Go(s.localstore)
	s.waitReveal(ctx)
	wg.Wait()

	s.chain()
	s.rest()
	s.stateStore()
}

// startRevealer registers the storage-lottery Revealer, so that any later
// build error and every stop wait for it, and only then starts its early
// reveal (#725).
func (b *Bee) startRevealer(r *storageincentives.Revealer, stopWaitForReveal bool) {
	b.revealGuard = r
	b.stopWaitForReveal = stopWaitForReveal
	r.StartEarlyReveal()
}

// shutdownAfterBuildError closes what a failed build opened. A pending
// reveal (an early reveal after a restart) is waited for, bounded by its
// reveal phase.
func (b *Bee) shutdownAfterBuildError(err error) {
	b.logger.Error(err, "got error, shutting down...")
	ctx, cancel := context.Background(), context.CancelFunc(func() {})
	if b.revealGuard != nil {
		if budget := b.revealGuard.WaitBudget(); budget > 0 {
			ctx, cancel = context.WithTimeout(ctx, budget)
		}
	}
	defer cancel()
	if err2 := b.Shutdown(ctx); err2 != nil {
		b.logger.Error(err2, "got error while shutting down")
	}
}

// Shutdown stops the node. A pending storage-lottery reveal is waited for
// until it is mined, its claim phase starts or ctx is done.
func (b *Bee) Shutdown(ctx context.Context) error {
	var (
		mErr   error
		mErrMu sync.Mutex
	)

	// if a shutdown is already in process, return here
	b.shutdownMutex.Lock()
	if b.shutdownInProgress {
		b.shutdownMutex.Unlock()
		return ErrShutdownInProgress
	}
	b.shutdownInProgress = true
	b.shutdownMutex.Unlock()

	// halt kademlia while shutting down other
	// components.
	if b.topologyHalter != nil {
		b.topologyHalter.Halt()
	}

	// halt p2p layer from accepting new connections
	// while shutting down other components
	if b.p2pHalter != nil {
		b.p2pHalter.Halt()
	}
	// progress names what the stop waits on in the "stop in progress"
	// line (#1053).
	progress := newStopProgress(b.localstoreCloser)
	interval, warnAfter := b.stopProgressTiming()

	// closeComponent closes c and records an error in mErr. closed, when
	// not nil, gets Close's result before the component leaves waiting_on,
	// so no progress line misses both.
	closeComponent := func(c io.Closer, component string, closed func(error)) {
		if c == nil {
			return
		}

		start := time.Now()
		b.logger.Debug("starting shutdown", "component", component)
		progress.begin(component)
		defer func() {
			progress.end(component)
			b.logger.Debug("finished shutdown", "component", component, "elapsed", time.Since(start))
		}()
		err := c.Close()
		if closed != nil {
			closed(err)
		}
		if err != nil {
			mErrMu.Lock()
			mErr = multierror.Append(mErr, fmt.Errorf("%s: %w", component, err))
			mErrMu.Unlock()
		}
	}
	// tryClose is a convenient closure which decrease
	// repetitive io.Closer tryClose procedure.
	tryClose := func(c io.Closer, component string) { closeComponent(c, component, nil) }

	runShutdown(ctx, shutdownSteps{
		progress: func(done <-chan struct{}) {
			progress.report(done, b.logger, interval, warnAfter)
		},
		refuseCommits: func() {
			if b.revealGuard != nil {
				b.revealGuard.BeginShutdown()
			}
		},
		api: func() {
			tryClose(b.apiCloser, "api")
			// Closing the server leaves hijacked websocket connections
			// open; closing the service tells their handlers to send a
			// close frame and return (Bee v2.8.4, #5671).
			tryClose(b.apiServiceCloser, "api service")

			ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
			defer cancel()

			if b.apiServer != nil {
				progress.begin(stopStepAPIServer)
				defer progress.end(stopStepAPIServer)
				if err := b.apiServer.Shutdown(ctx); err != nil {
					mErrMu.Lock()
					mErr = multierror.Append(mErr, fmt.Errorf("api server: %w", err))
					mErrMu.Unlock()
				}
			}
		},
		services: func() {
			var wg sync.WaitGroup
			for _, nc := range b.shutdownClosers() {
				wg.Go(func() { tryClose(nc.closer, nc.name) })
			}
			b.ctxCancel()
			wg.Wait()
		},
		p2p: func() {
			tryClose(b.p2pService, "p2p server")
			tryClose(b.priceOracleCloser, "price oracle service")
		},
		localstore: func() {
			// the agent samples the localstore, so it stops first; the
			// reveal wait does not need it
			tryClose(b.storageIncetivesCloser, "storage incentives agent")
			if b.localstoreCloser == nil {
				// no store, so none to leave dirty
				progress.storeDone(nil)
				return
			}
			closeComponent(b.localstoreCloser, stopStepLocalstore, progress.storeDone)
		},
		waitReveal: func(ctx context.Context) {
			if b.revealGuard == nil || !b.stopWaitForReveal {
				return
			}
			progress.begin(stopStepRevealWait)
			defer progress.end(stopStepRevealWait)
			if err := b.revealGuard.Wait(ctx); err != nil {
				b.logger.Info("stop: the storage-lottery reveal wait ended early", "error", err)
			}
		},
		chain: func() {
			if b.revealGuard != nil {
				tryClose(b.revealGuard, "storage incentives revealer")
			}

			var wg sync.WaitGroup
			wg.Go(func() {
				tryClose(b.transactionMonitorCloser, "transaction monitor")
				tryClose(b.transactionCloser, "transaction")
			})
			wg.Go(func() { tryClose(b.listenerCloser, "listener") })
			wg.Go(func() { tryClose(b.postageServiceCloser, "postage service") })
			wg.Wait()

			if b.ethClientCloser != nil {
				b.ethClientCloser()
			}
		},
		rest: func() {
			tryClose(b.accesscontrolCloser, "accesscontrol")
			tryClose(b.tracerCloser, "tracer")
			tryClose(b.topologyCloser, "topology driver")
			tryClose(b.stabilizationDetector, "stabilization detector")
		},
		stateStore: func() {
			// the localstore is closed before the state store, to avoid
			// ErrClosed or an incomplete flush
			tryClose(b.stateStoreCloser, "statestore")
			tryClose(b.stamperStoreCloser, "stamperstore")
			tryClose(b.resolverCloser, "resolver service")
		},
	})

	return mErr
}

var ErrShutdownInProgress = errors.New("shutdown in progress")

func isChainEnabled(o *Options, swapEndpoints []string, logger log.Logger) bool {
	if o.NodeMode == UltraLightMode {
		// node-mode: ultra-light runs without the chain backend whatever
		// endpoints are configured (Bee v2.8.4, #5596)
		logger.Info("chain backend disabled - starting in ultra-light mode", "node_mode", o.NodeMode)
		return false
	}
	chainDisabled := len(swapEndpoints) == 0
	lightMode := !o.FullNodeMode

	if lightMode && chainDisabled {
		logger.Info("chain backend disabled - starting in ultra-light mode",
			"full_node_mode", o.FullNodeMode,
			"blockchain-rpc-endpoints", swapEndpoints)
		return false
	}

	logger.Info("chain backend enabled - blockchain functionality available",
		"full_node_mode", o.FullNodeMode,
		"blockchain-rpc-endpoints", swapEndpoints)
	return true // all other modes operate require chain enabled
}

func validatePublicAddress(addr string) error {
	if addr == "" {
		return nil
	}

	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		return fmt.Errorf("%w", err)
	}
	if port == "" {
		return errors.New("port is empty")
	}
	if _, err := strconv.ParseUint(port, 10, 16); err != nil {
		return fmt.Errorf("port is not a valid number: %w", err)
	}
	// A port-only address (":1634") advertises the public IP peers observe on
	// this port, so it follows a change of public IP. Port 0 would advertise
	// an address nobody can dial. See #500.
	if host == "" {
		if port == "0" {
			return errors.New("port 0 is not a valid port for a port-only address")
		}
		return nil
	}
	if host == "localhost" {
		return errors.New("localhost is not a valid address")
	}

	ip := net.ParseIP(host)
	if ip != nil {
		if ip.IsLoopback() {
			return errors.New("loopback address is not a valid address")
		}
		if ip.IsPrivate() {
			return errors.New("private address is not a valid address")
		}
		return nil
	}

	idnaValidator := idna.New(
		idna.ValidateLabels(true),
		idna.VerifyDNSLength(true),
		idna.StrictDomainName(true),
		idna.CheckHyphens(true),
	)
	if _, err := idnaValidator.ToASCII(host); err != nil {
		return fmt.Errorf("invalid hostname: %w", err)
	}

	return nil
}

func batchStoreExists(s storage.StateStorer) (bool, error) {
	hasOne := false
	err := s.Iterate("batchstore_", func(key, value []byte) (stop bool, err error) {
		hasOne = true
		return true, err
	})

	return hasOne, err
}

// snapshotSkipReason explains why a postage snapshot would not be replayed, or
// returns an empty string when it would be. rebuild reports that the batch
// store is reset on start anyway (resync or dirty shutdown), so an existing
// store is no reason to skip.
func snapshotSkipReason(batchStoreExists, rebuild bool, mode api.BeeNodeMode) string {
	switch {
	case mode == api.UltraLightMode:
		return "ultra-light node does not sync postage data"
	case batchStoreExists && !rebuild:
		return "batch store already exists; use --resync to rebuild it from the snapshot"
	default:
		return ""
	}
}

// useEmbeddedSnapshot reports whether to rebuild the batch store from the
// embedded snapshot: mainnet, full or light node, and the store will be built
// from scratch (no store yet, or a rebuild wipes it), unless explicitly skipped.
func useEmbeddedSnapshot(skip, batchStoreExists, rebuild bool, networkID uint64, mode api.BeeNodeMode) bool {
	return !skip && snapshotSkipReason(batchStoreExists, rebuild, mode) == "" && networkID == mainnetNetworkID
}

// chooseSnapshotSource picks the snapshot source, if any. A file named by the
// operator wins on any network; skipReason says why it will not be used.
func chooseSnapshotSource(file string, skip, batchStoreExists, rebuild bool, networkID uint64, mode api.BeeNodeMode) (src snapshot.Source, skipReason string) {
	if file != "" {
		if reason := snapshotSkipReason(batchStoreExists, rebuild, mode); reason != "" {
			return nil, reason
		}
		return snapshot.File(file), ""
	}
	if useEmbeddedSnapshot(skip, batchStoreExists, rebuild, networkID, mode) {
		return snapshot.Embedded(archive.Getter{}), ""
	}
	return nil, ""
}

// optionalInt turns a zero-means-unset configuration value into the pointer
// kademlia's options use, so that "not set" and "set to zero" stay distinct.
//
// They are not the same thing here: a saturation limit of zero would mean every
// bin is saturated and the node connects to nobody, which is a configuration a
// node should be able to express and must never arrive at by leaving a flag out.
func optionalInt(v int) *int {
	if v <= 0 {
		return nil
	}
	return &v
}

// swapAddressSetting returns the address setting the swap set-up reads: the
// flag as before profiles when it is set, otherwise the chain profile's
// address when it differs from the one pkg/config knows for the chain, and
// otherwise empty, which keeps the set-up's own default and its log line.
func swapAddressSetting(flag string, profileAddr common.Address, chainID int64, known func(config.ChainConfig) common.Address) string {
	if flag != "" {
		return flag
	}
	cfg, found := config.GetByChainID(chainID)
	if profileAddr == (common.Address{}) || (found && profileAddr == known(cfg)) {
		return ""
	}
	return profileAddr.Hex()
}

// lotteryVersions is the redistribution version list the lottery plays
// with (#947). On a refused start (spec section 12) it is the list of the
// network-ID profile with the flags, which is today's configuration; the
// owed reveal then follows the commit's own target (Revealer.roundAddress).
func lotteryVersions(refused bool, chainCfg config.ChainConfig, fallback *chainprofile.Profile, chainID int64) []config.ContractVersion {
	if refused && fallback != nil {
		cfg, _ := fallback.ChainConfig(chainID)
		return cfg.RedistributionVersions
	}
	return chainCfg.RedistributionVersions
}

// recordSeed is the redistribution address the persisted chain record
// starts from before the first commit of this run: the persisted one when
// there is one, so that ConfirmChain keeps confirming it, otherwise the
// address played before the switch. recordChain sets the address of each
// commit's round before the commit's write (#947).
func recordSeed(versions []config.ContractVersion, persisted storageincentives.ChainState, havePersisted bool) common.Address {
	switch {
	case havePersisted && persisted.RedistributionAddress != (common.Address{}):
		return persisted.RedistributionAddress
	case len(versions) > 0:
		return versions[0].Address
	default:
		return common.Address{}
	}
}

// startupRoundLength is the round length a commit stored before this start
// was made with: the persisted one, or the compiled-in 152 of every build
// before the persisted chain state (spec section 5.3).
func startupRoundLength(persisted storageincentives.ChainState, havePersisted bool) uint64 {
	if havePersisted && persisted.RoundLength != 0 {
		return persisted.RoundLength
	}
	return storageincentives.DefaultBlocksPerRound
}

// lotteryInputs is what the storage lottery's set-up in NewBee depends on.
type lotteryInputs struct {
	// pending is the refusal collected so far, or nil.
	pending error
	// profile is the resolved chain profile; fallback the network-ID one
	// with the flags applied.
	profile  chainprofile.Profile
	fallback *chainprofile.Profile
	// chainID is the chain the endpoint serves.
	chainID int64
	// persisted is what the node last committed with, when havePersisted.
	persisted     storageincentives.ChainState
	havePersisted bool
	// owedRound is the newest round with a commit key and no reveal, when
	// owed.
	owedRound uint64
	// owedLength is the owed round's stored round length, 0 for a round of
	// epoch 0, which has the startup length (#1026).
	owedLength uint64
	owed       bool
}

// postageAheadOfHeadError is the start-up refusal when the stored postage
// block is ahead of the chain head: a wrong endpoint or a renumbering of
// the chain (spec section 7).
func postageAheadOfHeadError(blockHeight uint64, checks int, stored uint64) error {
	return fmt.Errorf(
		"blockchain-rpc-endpoint reports block %d after %d checks, but the local batch store has already synced past it to block %d. "+
			"Either the RPC endpoint is now serving a different chain than it was on a previous run, or the chain's block numbers were renumbered (they restarted or stepped back). "+
			"Confirm that blockchain-rpc-endpoint points to the correct network (compare its eth_chainId and current block height against a second, trusted endpoint). "+
			"Once the RPC is correct, or after a renumbering, restart with --resync to rebuild the batch store from the chain as it is now; --resync also clears the highest block the storage lottery has seen, and keeps its round data. "+
			"--resync does not reset the transaction nonce floor: after a renumbering, also start once with transaction-reset-nonce-floor, for the floor and for pending transactions left from the old chain, then remove that setting",
		blockHeight, checks, stored,
	)
}

// clearHighestHeadOnResync clears the storage lottery's record of the
// highest head seen when the node starts with --resync, and nothing else
// of its state: the round data holds the commit keys an owed reveal needs
// (spec section 7, "Recovery after a confirmed renumbering"). A failure is
// logged: the record then stays, and the node does not play until the
// heads are back at it.
func clearHighestHeadOnResync(logger log.Logger, store storage.StateStorer, resync bool) {
	if !resync {
		return
	}
	if err := storageincentives.ClearHighestHead(store); err != nil {
		logger.Error(err, "resync: the storage lottery's highest head seen was not cleared")
	}
}

// lotteryPlan is how NewBee sets up the storage lottery.
type lotteryPlan struct {
	// roundLength is the stated round length, 0 with auto.
	roundLength uint64
	// versions is the redistribution version list the lottery plays
	// with: the profile's, or on a refused start the network-ID
	// profile's (#947).
	versions []config.ContractVersion
	// startupLength is the round length a round committed before this
	// start is revealed with.
	startupLength uint64
	// persist is what the node commits with, persisted before a commit.
	persist storageincentives.ChainState
	// startEarlyReveal is false when an owed reveal cannot be sent.
	startEarlyReveal bool
	// refusal is pending with what the plan adds, or nil.
	refusal error
}

// planLottery decides the storage lottery's set-up (spec sections 5.3 and
// 12). On a refused start the reveal goes to the contract the node last
// committed to; a round committed before the start is revealed with the
// length it was committed with; and when a reveal is owed on another chain
// than the endpoint's, the early reveal does not start and the refusal
// names the chain, the round and the last block for it.
func planLottery(in lotteryInputs) lotteryPlan {
	p := lotteryPlan{refusal: in.pending, startEarlyReveal: true}
	p.startupLength = startupRoundLength(in.persisted, in.havePersisted)
	owedLength := p.startupLength
	if in.owedLength != 0 {
		owedLength = in.owedLength
	}
	si := in.profile.StorageIncentives
	// The block counts inside a phase must fit a stated length (spec
	// sections 5.1 and 5.5). A learned length is checked against them when
	// it is learned; the bounds that do not depend on the length are
	// checked at start in either case.
	var countsErr error
	if si.Auto {
		countsErr = storageincentives.ValidateFixedCounts(si.PhaseCheckBlocks, si.CancelAtRemainingBlocks)
	} else {
		p.roundLength = si.BlocksPerRound
		countsErr = storageincentives.ValidateRoundCounts(si.BlocksPerRound, si.PhaseCheckBlocks, si.CancelAtRemainingBlocks)
	}
	if countsErr != nil {
		if in.owed {
			countsErr = fmt.Errorf("%w; a reveal is owed for round %d and must be mined by block %d", countsErr, in.owedRound, storageincentives.LastRevealBlock(in.owedRound, owedLength))
		}
		p.refusal = errors.Join(p.refusal, fmt.Errorf("chain profile: %w", countsErr))
	}
	refused := p.refusal != nil

	cfg, _ := in.profile.ChainConfig(in.chainID)
	p.versions = lotteryVersions(refused, cfg, in.fallback, in.chainID)
	// every later round length must fit the block counts too (rule V5),
	// and its first block the final epoch 0 length, which a flag may have
	// set after the profile was read (rule V4, #1026)
	if !refused {
		if err := epochCountsError(si, p.roundLength, p.versions); err != nil {
			p.refusal = errors.Join(p.refusal, fmt.Errorf("chain profile: %w", err))
		}
	}
	p.persist = storageincentives.ChainState{
		RoundLength:           p.roundLength,
		ChainID:               in.chainID,
		RedistributionAddress: recordSeed(p.versions, in.persisted, in.havePersisted),
	}

	if refused && in.havePersisted && in.chainID != in.persisted.ChainID && in.owed {
		last := storageincentives.LastRevealBlock(in.owedRound, owedLength)
		p.refusal = errors.Join(p.refusal, fmt.Errorf("a reveal is owed on chain %d for round %d and must be mined by block %d, but the blockchain rpc endpoint is on chain %d; point the node at chain %d before then",
			in.persisted.ChainID, in.owedRound, last, in.chainID, in.persisted.ChainID))
		p.startEarlyReveal = false
	}
	return p
}

// loadPersistedChain reads what the node last committed with. An entry
// that cannot be decoded counts as none, with one error logged: the early
// reveal then uses the compiled-in round length of 152 and the network-ID
// configuration, rather than the node stopping before it can send an owed
// reveal.
func loadPersistedChain(logger log.Logger, store storage.StateStorer) (storageincentives.ChainState, bool, error) {
	cs, ok, err := storageincentives.LoadChainState(store)
	if errors.Is(err, storageincentives.ErrChainStateUnreadable) {
		logger.Error(err, "ignoring the persisted chain state; a reveal owed from before this start uses 152-block rounds and the network ID's configuration")
		return storageincentives.ChainState{}, false, nil
	}
	return cs, ok, err
}

// withLotteryRefusal adds a refusal that applies only to a node that runs
// the storage incentives, such as a malformed redistribution-address, which
// before profiles refused only such a node.
func withLotteryRefusal(pending, lottery error, runsLottery bool) error {
	if !runsLottery || lottery == nil {
		return pending
	}
	return errors.Join(pending, lottery)
}

// epochCountsError checks the round lengths of the epochs after epoch 0
// (#1026): each must fit the block counts inside a phase (rule V5), and
// each epoch's first block must be a first block of a round under its
// length and the one before (rule V4), with epoch 0's length l0 (0 with
// auto, checked when it is learned).
func epochCountsError(si chainprofile.StorageIncentives, l0 uint64, versions []config.ContractVersion) error {
	var errs []error
	// redistribution-blocks-per-round auto, set by flag after the profile
	// was read, is refused next to a later epoch, as at profile load
	if si.Auto && len(config.LaterEpochs(versions)) > 0 {
		errs = append(errs, chainprofile.ErrAutoWithEpochs)
	}
	for i, e := range config.LaterEpochs(versions) {
		if err := storageincentives.ValidateRoundCounts(e.Length, si.PhaseCheckBlocks, si.CancelAtRemainingBlocks); err != nil {
			errs = append(errs, fmt.Errorf("the round length of epoch %d, from block %d: %w", i+1, e.FromBlock, err))
		}
	}
	if _, err := config.ScheduleOf(l0, versions); err != nil {
		errs = append(errs, err)
	}
	return errors.Join(errs...)
}

// newRoundTracker builds the round tracker the storage lottery plays with
// (spec section 5): a stated length, or auto, checked against the
// contracts through reader at real heads of backend. While auto learns, it
// reads a real head at least every 10 blocks, more often with a smaller
// block-sync-interval. A learned length goes to the revealer's commits,
// and each confirming check's block to the persisted chain state. The
// later epochs of versions, each with its stated length, follow epoch 0,
// and each one's contracts are read before it starts (#1026).
func newRoundTracker(logger log.Logger, si chainprofile.StorageIncentives, stated uint64, backend transaction.Backend, blockTime func() time.Duration, blockSyncInterval uint64, revealer *storageincentives.Revealer, reader redistribution.RoundReader, failures *chaincheck.Failures, versions []config.ContractVersion) *storageincentives.RoundTracker {
	return storageincentives.NewRoundTracker(storageincentives.RoundTrackerOptions{
		Length: stated,
		Auto:   si.Auto,
		Later:  config.LaterEpochs(versions),
		EpochReader: func(epoch int) redistribution.RoundReader {
			r, _ := redistribution.RoundReaderForVersion(reader, config.VersionIndexIn(versions, epoch, 0))
			return r
		},
		Reader: reader,
		Head: func(ctx context.Context) (uint64, error) {
			h, err := backend.HeaderByNumber(ctx, nil)
			if err != nil {
				return 0, err
			}
			if h == nil || h.Number == nil {
				return 0, errors.New("latest block header unavailable")
			}
			revealer.ObserveHead(h.Number.Uint64())
			return h.Number.Uint64(), nil
		},
		BlockTime:        blockTime,
		PhaseCheckBlocks: si.PhaseCheckBlocks,
		LearnEveryBlocks: min(blockSyncInterval, 10),
		Validate: func(l uint64) error {
			return storageincentives.ValidateRoundCounts(l, si.PhaseCheckBlocks, si.CancelAtRemainingBlocks)
		},
		OnLearned:   revealer.SetChainRoundLength,
		OnConfirmed: revealer.ConfirmChain,
		OwedAtStart: revealer.OwedAtStart,
		Failures:    failures,
		Logger:      logger,
	})
}
