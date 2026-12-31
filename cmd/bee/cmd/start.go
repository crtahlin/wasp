// Copyright 2020 The Swarm Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package cmd

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	_ "embed"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"os/signal"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"

	"github.com/ethersphere/bee/v2"
	"github.com/ethersphere/bee/v2/pkg/accesscontrol"
	"github.com/ethersphere/bee/v2/pkg/bmt"
	"github.com/ethersphere/bee/v2/pkg/bmtpool"
	chaincfg "github.com/ethersphere/bee/v2/pkg/config"
	"github.com/ethersphere/bee/v2/pkg/crypto"
	"github.com/ethersphere/bee/v2/pkg/keccak"
	"github.com/ethersphere/bee/v2/pkg/keystore"
	filekeystore "github.com/ethersphere/bee/v2/pkg/keystore/file"
	memkeystore "github.com/ethersphere/bee/v2/pkg/keystore/mem"
	"github.com/ethersphere/bee/v2/pkg/log"
	"github.com/ethersphere/bee/v2/pkg/node"
	"github.com/ethersphere/bee/v2/pkg/resolver/multiresolver"
	"github.com/ethersphere/bee/v2/pkg/swarm"
	"github.com/kardianos/service"
	"github.com/spf13/cobra"
)

const (
	serviceName      = "SwarmBeeSvc"
	libp2pPKFilename = "libp2p_v2"
)

//go:embed bee-welcome-message.txt
var beeWelcomeMessage string

func (c *command) initStartCmd() (err error) {
	cmd := &cobra.Command{
		Use:               "start",
		Short:             "Start a Swarm node",
		PersistentPreRunE: c.CheckUnknownParams,
		RunE: func(cmd *cobra.Command, args []string) (err error) {
			if len(args) > 0 {
				return cmd.Help()
			}

			logger := c.logger

			fmt.Print(beeWelcomeMessage)
			// This is not upstream Bee. Say so at boot: an operator reading logs
			// months from now must be able to tell what they are running, and
			// which upstream release it derives from.
			logger.Warning("this is wasp, an unofficial experimental build of Bee; it is not affiliated with or supported by the Swarm Foundation, and carries changes not reviewed by the Bee maintainers")
			logger.Info("version", "version", bee.Version, "fork_version", bee.ForkVersion, "upstream_base", bee.UpstreamBase)

			// Resolve the node mode before the node is built, so that an invalid
			// configuration exits with a non-zero status, and before the keystore
			// is unlocked.
			nodeMode, err := c.resolveNodeMode(logger)
			if err != nil {
				return err
			}

			// ctx is global context of bee node; which is canceled after interrupt signal is received.
			ctx, cancel := context.WithCancel(context.Background())
			sysInterruptChannel := make(chan os.Signal, 1)
			signal.Notify(sysInterruptChannel, syscall.SIGINT, syscall.SIGTERM)

			go func() {
				select {
				case <-sysInterruptChannel:
					logger.Info("received interrupt signal")
					cancel()
				case <-ctx.Done():
				}
			}()

			// Building bee node can take up some time (because node.NewBee(...) is compute have function )
			// Because of this we need to do it in background so that program could be terminated when interrupt signal is received
			// while bee node is being constructed.
			respC := buildBeeNodeAsync(ctx, c, cmd, logger, nodeMode)

			// A failed build used to be logged here and nothing more, so RunE
			// returned nil and the process exited 0. systemd then reported
			// "Deactivated successfully" and Restart=always restarted it every
			// few seconds, so a bad configuration value looped indefinitely
			// while systemctl is-active still said active (issue #490).
			// The lifecycle keeps the error and RunE returns it, so the process
			// exits non-zero and main can map a configuration error to its own
			// status.
			lc := &lifecycle{
				ctx:    ctx,
				cancel: cancel,
				build: awaitBuild(func() (runningNode, error) {
					resp := <-respC
					if resp.err != nil {
						return nil, resp.err
					}
					return resp.bee, nil
				}),
				interrupts: sysInterruptChannel,
				logger:     logger,
			}

			p := &program{
				start: lc.start,
				stop: func() {
					lc.stop()

					// Last, after the final log line: the sink buffers, so
					// without this the lines an operator most wants — the ones
					// explaining why the node stopped — are still in the queue
					// when the process exits. Bounded internally, so a log
					// consumer that has gone away cannot hold the exit open.
					if err := log.CloseAsyncSinks(); err != nil {
						fmt.Fprintln(os.Stderr, err)
					}
				},
			}

			if c.isWindowsService {
				s, err := service.New(p, &service.Config{
					Name:        serviceName,
					DisplayName: "Bee",
					Description: "Bee, Swarm client.",
				})
				if err != nil {
					return err
				}

				if err = s.Run(); err != nil {
					return err
				}
			} else {
				// start blocks until some interrupt is received
				p.start()
				p.stop()
			}

			// Returned after stop() so shutdown still runs and the async log
			// sinks are still closed: the exit status changes, the teardown
			// does not.
			if err := lc.err(); err != nil {
				return err
			}

			// A node that stopped on its own carries the cause, so the exit
			// status says why instead of reporting success (#583).
			if n, ok := lc.built().(*node.Bee); ok && n != nil {
				if cause := n.StopCause(); cause != nil {
					return fmt.Errorf("node stopped: %w", cause)
				}
			}

			return nil
		},
		PreRunE: func(cmd *cobra.Command, args []string) error {
			if err := c.preRun(cmd); err != nil {
				return err
			}
			c.bindBlockchainRpcConfig(cmd)
			c.bindTracingConfig(cmd)
			c.warnDeprecatedTracingKeys()
			c.warnTracingTLSWithoutCA()
			return nil
		},
	}

	c.setAllFlags(cmd)
	c.root.AddCommand(cmd)
	return nil
}

type buildBeeNodeResp struct {
	bee *node.Bee
	err error
}

func buildBeeNodeAsync(ctx context.Context, c *command, cmd *cobra.Command, logger log.Logger, nodeMode node.NodeMode) <-chan buildBeeNodeResp {
	respC := make(chan buildBeeNodeResp, 1)

	go func() {
		bee, err := buildBeeNode(ctx, c, cmd, logger, nodeMode)
		respC <- buildBeeNodeResp{bee, err}
	}()

	return respC
}

// simdSelectedBy distinguishes an operator's explicit choice from the default,
// so a log line is enough to tell which happened.
func simdSelectedBy(explicit bool) string {
	if explicit {
		return "configuration"
	}
	return "cpu-detection"
}

func buildBeeNode(ctx context.Context, c *command, cmd *cobra.Command, logger log.Logger, nodeMode node.NodeMode) (*node.Bee, error) {
	if err := checkPostageSnapshotOptions(c.config.GetBool(optionSkipPostageSnapshot), c.config.GetString(optionPostageSnapshotFile)); err != nil {
		return nil, err
	}

	var err error

	// If the resolver is specified, resolve all connection strings
	// and fail on any errors.
	var resolverCfgs []multiresolver.ConnectionConfig
	resolverEndpoints := c.config.GetStringSlice(optionNameResolverEndpoints)
	if len(resolverEndpoints) > 0 {
		resolverCfgs, err = multiresolver.ParseConnectionStrings(resolverEndpoints)
		if err != nil {
			return nil, fmt.Errorf("parse resolver endpoints: %w", err)
		}
	}

	signerConfig, err := c.configureSigner(cmd, logger)
	if err != nil {
		return nil, fmt.Errorf("configure signer: %w", err)
	}

	bootNode := c.config.GetBool(optionNameBootnodeMode)
	// With node-mode unset, full-node decides as before Bee v2.8.4; with
	// node-mode set, the mode does (resolveNodeMode).
	fullNode := c.config.GetBool(optionNameFullNode)
	if nodeMode != "" {
		fullNode = nodeMode == node.FullMode
	}

	if bootNode && !fullNode {
		return nil, errors.New("boot node must be started as a full node")
	}

	mainnet := c.config.GetBool(optionNameMainNet)
	userHasSetNetworkID := c.config.IsSet(optionNameNetworkID)

	// if the user has provided a value - we use it and overwrite the default
	// if mainnet is true then we only accept networkID value 1, error otherwise
	// if the user has not provided a network ID but mainnet is true - just overwrite with mainnet network ID (1)
	// in all the other cases we default to test network ID (10)
	networkID := chaincfg.Testnet.NetworkID

	if userHasSetNetworkID {
		networkID = c.config.GetUint64(optionNameNetworkID)
		if mainnet && networkID != chaincfg.Mainnet.NetworkID {
			return nil, errors.New("provided network ID does not match mainnet")
		}
	} else if mainnet {
		networkID = chaincfg.Mainnet.NetworkID
	}

	bootNodes := bootNodesByNetworkID(networkID)
	if c.config.IsSet(optionNameBootnodes) {
		bootNodes = c.config.GetStringSlice(optionNameBootnodes)
	}

	// The chain profile (#902). Refusals found while loading it are not
	// returned here: the node raises them after its early reveal has
	// started, so that a reveal owed at a refused restart is still sent.
	chainProfile := resolveChainProfile(c.config, logger, networkID)

	staticNodesOpt := c.config.GetStringSlice(optionNameStaticNodes)
	staticNodes := make([]swarm.Address, 0, len(staticNodesOpt))
	for _, p := range staticNodesOpt {
		addr, err := swarm.ParseHexAddress(p)
		if err != nil {
			return nil, fmt.Errorf("invalid swarm address %q configured for static node", p)
		}

		staticNodes = append(staticNodes, addr)
	}
	if len(staticNodes) > 0 && !bootNode {
		return nil, errors.New("static nodes can only be configured on bootnodes")
	}

	var neighborhoodSuggester string
	if networkID == chaincfg.Mainnet.NetworkID {
		neighborhoodSuggester = c.config.GetString(optionNameNeighborhoodSuggester)
	}

	// SIMD hashing is on by default wherever the CPU can run it, and off
	// everywhere else. It measured 25% off reserve-sample wall clock on bench-1
	// (92.0s to 69.0s over 243 runs), which is worth having without an operator
	// needing to know the flag exists. See issue #54.
	//
	// It cannot simply default to true: bee refuses to start when the flag is
	// set on hardware without AVX2, so a blanket default would stop every ARM
	// and older x86 node from booting.
	//
	// An explicit setting is still honoured strictly, including that refusal.
	// Someone who asked for SIMD and cannot have it should be told, not quietly
	// given the slow path — the whole point of asking was to be sure.
	simdSupported := runtime.GOOS == "linux" && runtime.GOARCH == "amd64" && keccak.HasSIMD()
	// IsSet is false for an option nobody mentioned and true for one set on the
	// command line, in the config file, or through BEE_USE_SIMD_HASHING —
	// including when it is set to the same value as the flag default. It does
	// not count the default itself, because viper looks it up with flagDefault
	// disabled. TestSimdOptionDetection pins all four cases, since the whole
	// default rests on that distinction.
	simdChosen := c.config.IsSet(optionUseSIMD)
	useSIMD := simdSupported
	if simdChosen {
		useSIMD = c.config.GetBool(optionUseSIMD)
	}
	if useSIMD {
		if simdChosen && (runtime.GOOS != "linux" || runtime.GOARCH != "amd64") {
			return nil, fmt.Errorf("SIMD hashing requires linux/amd64 (this build is %s/%s)", runtime.GOOS, runtime.GOARCH)
		}
		if simdChosen && !keccak.HasSIMD() {
			return nil, errors.New("SIMD hashing requires a CPU with AVX2 or AVX-512; this CPU has neither")
		}
		bmt.SetSIMDOptIn(true)
		// Rebuild the global bmtpool instance so the new SIMDOptIn value
		// is reflected in the pool created for hot-path BMT hashing.
		bmtpool.Rebuild()
		// SIMD hashing runs foreign machine code (the XKCP blob) on a scratch
		// stack, not on the goroutine stack — see pkg/keccak and issue #92.
		// Running it on a goroutine stack corrupted memory and killed the node
		// within ~12 minutes under load; with the scratch stack it soaked 7.6
		// hours clean at 113 peers.
		//
		// Still Info-with-detail rather than silent: this is an opt-in path
		// with hand-written assembly and a pre-compiled binary blob in it, and
		// an operator debugging an odd crash should be able to see from the
		// logs whether it was active.
		logger.Info("SIMD hashing enabled",
			"batch_width", keccak.BatchWidth(), "avx512", keccak.HasAVX512(),
			"selected_by", simdSelectedBy(simdChosen))
	} else if !simdChosen && !simdSupported {
		// Say so once at startup. An operator comparing two machines and
		// wondering why one samples faster should not have to guess.
		logger.Debug("SIMD hashing not available on this platform",
			"os", runtime.GOOS, "arch", runtime.GOARCH, "avx2_or_avx512", keccak.HasSIMD())
	}

	nodeOptions := &node.Options{
		Addr:                            c.config.GetString(optionNameP2PAddr),
		AllowPrivateCIDRs:               c.config.GetBool(optionNameAllowPrivateCIDRs),
		APIAddr:                         c.config.GetString(optionNameAPIAddr),
		EnableWSS:                       c.config.GetBool(optionNameP2PWSSEnable),
		WSSAddr:                         c.config.GetString(optionP2PWSSAddr),
		AutoTLSStorageDir:               filepath.Join(c.config.GetString(optionNameDataDir), "autotls"),
		BlockchainRpcDialTimeout:        c.config.GetDuration(configKeyBlockchainRpcDialTimeout),
		BlockchainRpcTLSTimeout:         c.config.GetDuration(configKeyBlockchainRpcTLSTimeout),
		BlockchainRpcIdleTimeout:        c.config.GetDuration(configKeyBlockchainRpcIdleTimeout),
		BlockchainRpcKeepalive:          c.config.GetDuration(configKeyBlockchainRpcKeepalive),
		BlockProfile:                    c.config.GetBool(optionNamePProfBlock),
		PostageStallShutdown:            c.config.GetDuration(optionNamePostageStallShutdown),
		StopWaitForReveal:               c.config.GetBool(optionNameStopWaitForReveal),
		PushsyncRepeatFastPath:          pushsyncRepeatFastPath(c.config),
		PushsyncWidenOnWantSelf:         pushsyncWidenOnWantSelf(c.config),
		PushsyncWaitOnOverdraft:         pushsyncWaitOnOverdraft(c.config),
		BootnodeMode:                    bootNode,
		Bootnodes:                       bootNodes,
		CacheCapacity:                   c.config.GetUint64(optionNameCacheCapacity),
		AutoTLSCAEndpoint:               c.config.GetString(optionAutoTLSCAEndpoint),
		ChequebookEnable:                c.config.GetBool(optionNameChequebookEnable),
		ChequebookVerification:          c.config.GetBool(optionNameChequebookVerification),
		ChequebookMinBalance:            c.config.GetString(optionNameChequebookMinBalance),
		CORSAllowedOrigins:              c.config.GetStringSlice(optionCORSAllowedOrigins),
		DataDir:                         c.config.GetString(optionNameDataDir),
		DBBlockCacheCapacity:            c.config.GetUint64(optionNameDBBlockCacheCapacity),
		DBDisableSeeksCompaction:        c.config.GetBool(optionNameDBDisableSeeksCompaction),
		StorageEngine:                   c.config.GetString(optionNameStorageEngine),
		ReserveProofMode:                c.config.GetString(optionNameReserveProofMode),
		ReserveCapacity:                 c.config.GetUint64(optionNameReserveCapacity),
		DBOpenFilesLimit:                c.config.GetUint64(optionNameDBOpenFilesLimit),
		DBWriteBufferSize:               c.config.GetUint64(optionNameDBWriteBufferSize),
		DBCompactionL0Trigger:           c.config.GetInt(optionNameDBCompactionL0Trigger),
		DBWriteSlowdownTrigger:          c.config.GetInt(optionNameDBWriteSlowdownTrigger),
		DBWritePauseTrigger:             c.config.GetInt(optionNameDBWritePauseTrigger),
		EnableStorageIncentives:         c.config.GetBool(optionNameStorageIncentivesEnable),
		FirstBlockReveal:                c.config.GetBool(optionNameFirstBlockReveal),
		EnableWS:                        c.config.GetBool(optionNameP2PWSEnable),
		AutoTLSDomain:                   c.config.GetString(optionAutoTLSDomain),
		AutoTLSRegistrationEndpoint:     c.config.GetString(optionAutoTLSRegistrationEndpoint),
		FullNodeMode:                    fullNode,
		NodeMode:                        nodeMode,
		BpsBroker:                       c.config.GetBool(optionNameBpsBroker),
		PostageSnapshotFile:             c.config.GetString(optionPostageSnapshotFile),
		FeeHistoryBlockCount:            c.config.GetUint64(optionNameFeeHistoryBlockCount),
		TransactionFeePriorityMin:       c.config.GetString(optionNameTransactionFeePriorityMin),
		TransactionFeePriorityMax:       c.config.GetString(optionNameTransactionFeePriorityMax),
		LightNodeLimit:                  c.config.GetInt(optionNameLightNodeLimit),
		UltraLightNodeLimit:             c.config.GetInt(optionNameUltraLightNodeLimit),
		P2PMaxConnectionsPerIP:          c.config.GetInt(optionNameP2PMaxConnectionsPerIP),
		P2PConnectionRatePerIP:          c.config.GetFloat64(optionNameP2PConnectionRatePerIP),
		P2PConnectionBurstPerIP:         c.config.GetInt(optionNameP2PConnectionBurstPerIP),
		P2PInboundConnectionRate:        c.config.GetFloat64(optionNameP2PInboundConnectionRate),
		P2PInboundConnectionBurst:       c.config.GetInt(optionNameP2PInboundConnectionBurst),
		P2PInboundConnectionLimitSet:    c.config.IsSet(optionNameP2PInboundConnectionRate) || c.config.IsSet(optionNameP2PInboundConnectionBurst),
		P2PStreamLimits:                 inboundStreamLimits(c.config),
		Logger:                          logger,
		MinimumStorageRadius:            c.config.GetUint(optionMinimumStorageRadius),
		MutexProfile:                    c.config.GetBool(optionNamePProfMutex),
		NATAddr:                         c.config.GetString(optionNameNATAddr),
		NATWSSAddr:                      c.config.GetString(optionNATWSSAddr),
		NeighborhoodSuggester:           neighborhoodSuggester,
		PaymentEarly:                    c.config.GetInt64(optionNamePaymentEarly),
		PaymentThreshold:                c.config.GetString(optionNamePaymentThreshold),
		PaymentTolerance:                c.config.GetInt64(optionNamePaymentTolerance),
		RefreshAllowanceAccrual:         c.config.GetString(optionNameRefreshAllowanceAccrual),
		PriceOracleAddress:              c.config.GetString(optionNamePriceOracleAddress),
		ReserveCapacityDoubling:         c.config.GetInt(optionReserveCapacityDoubling),
		MaxReserveCapacityDoubling:      c.config.GetInt(optionMaxReserveCapacityDoubling),
		RedistributionSyncRateThreshold: c.config.GetInt(optionRedistributionSyncRateThreshold),
		ResolverConnectionCfgs:          resolverCfgs,
		Resync:                          c.config.GetBool(optionNameResync),
		RetrievalCaching:                c.config.GetBool(optionNameRetrievalCaching),
		LocalIngestEnable:               c.config.GetBool(optionNameLocalIngestEnable),
		LocalIngestLimit:                c.config.GetUint64(optionNameLocalIngestLimit),
		ProvidersEnable:                 c.config.GetBool(optionNameProvidersEnable),
		ProvidersPaymentThreshold:       c.config.GetString(optionNameProvidersPaymentThreshold),
		ProvidersCreditBudget:           c.config.GetString(optionNameProvidersCreditBudget),
		StakeRecoveryOnStartup:          c.config.GetString(optionNameStakeRecoveryOnStartup),
		StatestoreCacheCapacity:         c.config.GetUint64(optionNameStateStoreCacheCapacity),
		StaticNodes:                     staticNodes,
		SwapEnable:                      c.config.GetBool(optionNameSwapEnable),
		SwapFactoryAddress:              c.config.GetString(optionNameSwapFactoryAddress),
		SwapInitialDeposit:              c.config.GetString(optionNameSwapInitialDeposit),
		TargetNeighborhood:              c.config.GetString(optionNameTargetNeighborhood),
		TracingEnabled:                  c.config.GetBool(configKeyTracingEnabled),
		TracingEndpoint:                 c.config.GetString(configKeyTracingEndpoint),
		TracingInsecure:                 c.config.GetBool(configKeyTracingInsecure),
		TracingCAFile:                   c.config.GetString(configKeyTracingCAFile),
		TracingProtocol:                 c.config.GetString(configKeyTracingProtocol),
		TracingSamplingRatio:            c.config.GetFloat64(configKeyTracingSamplingRatio),
		TracingServiceName:              c.config.GetString(configKeyTracingServiceName),
		TrxDebugMode:                    c.config.GetBool(optionNameTransactionDebugMode),
		TransactionResetNonceFloor:      c.config.GetBool(optionNameTransactionResetNonceFloor),
		TransactionMinFeeCap:            c.config.GetUint64(optionNameTransactionMinFeeCap),
		TransactionMaxFeeCap:            c.config.GetUint64(optionNameTransactionMaxFeeCap),
		WarmupTime:                      c.config.GetDuration(optionWarmUpTime),
		WelcomeMessage:                  c.config.GetString(optionWelcomeMessage),
		SamplerReadConcurrency:          c.config.GetInt(optionNameSamplerReadConcurrency),
		SamplerSortWindow:               c.config.GetInt(optionNameSamplerSortWindow),
		ReserveHasConcurrency:           c.config.GetInt(optionNameReserveHasConcurrency),
		ReserveEvictionRate:             reserveEvictionRate(c.config),
		KademliaSaturationPeers:         c.config.GetInt(optionNameKademliaSaturationPeers),
		KademliaOverSaturationPeers:     c.config.GetInt(optionNameKademliaOverSaturationPeers),
		PullSyncMaxChunksPerSecond:      c.config.GetInt(optionNamePullSyncMaxChunksPerSecond),
		PullerMaxChunksPerSecond:        c.config.GetInt(optionNamePullerMaxChunksPerSecond),
		PullerRecalcPeersDur:            c.config.GetDuration(optionNamePullSyncRecalcInterval),
		ReserveWakeUpDuration:           c.config.GetDuration(optionNameReserveWakeUpDuration),
		ReserveBatchSweepInterval:       c.config.GetDuration(optionNameReserveBatchSweepInterval),
		WhitelistedWithdrawalAddress:    c.config.GetStringSlice(optionNameWhitelistedWithdrawalAddress),
	}
	applyChainProfile(nodeOptions, chainProfile)
	warnRemovedJoinEarlyKeys(logger, c.config.IsSet)

	b, err := node.NewBee(ctx, c.config.GetString(optionNameP2PAddr), signerConfig.publicKey, signerConfig.signer, networkID, logger, signerConfig.libp2pPrivateKey, signerConfig.pssPrivateKey, signerConfig.session, nodeOptions)

	return b, err
}

// nodeModeBootnode is the node-mode value for bootnodes. It is a config-level
// mode: the node runs as a full node with bootnode-mode set, exactly as a full
// node configured with the deprecated bootnode-mode option.
const nodeModeBootnode = "bootnode"

// resolveNodeMode determines the node mode from node-mode (Bee v2.8.4,
// #5596). wasp combines it with its own options in two regimes.
//
// node-mode unset: the node behaves exactly as wasp did before the option
// existed. The mode is left empty: full-node decides whether the node is a
// full node, and NewBee decides between light and ultra-light from whether
// the chain backend has endpoints, which may come from a chain profile
// (#902). Unlike Bee, wasp neither infers a mode here nor warns that the
// inference will be removed: the endpoints are not known before the chain
// profile is loaded, so an inference here could pick the wrong mode, and
// every configuration that started before must keep starting.
//
// node-mode set: Bee's explicit regime. The mode owns the config. Options
// the mode implies are enabled unless the operator explicitly disabled them
// (bootnodes are exempt), options the mode cannot support are rejected when
// explicitly enabled, and a blockchain RPC endpoint is required for light,
// full and bootnodes, from blockchain-rpc-endpoint or a chain profile. An
// unset chequebook-enable follows swap-enable. node-mode: bootnode runs as a
// full node with bootnode-mode set. Implied values are written back to
// config so the rest of node startup picks them up.
func (c *command) resolveNodeMode(logger log.Logger) (node.NodeMode, error) {
	raw := c.config.GetString(optionNameNodeMode)
	if raw == "" {
		return "", nil
	}
	mode, err := c.resolveExplicitNodeMode(logger, raw)
	if err != nil {
		return "", err
	}
	if err := c.validateNodeModeOptions(mode); err != nil {
		return "", err
	}
	return mode, nil
}

// resolveExplicitNodeMode applies the regime in which node-mode is set. The
// value is matched case-insensitively, ignoring surrounding whitespace.
func (c *command) resolveExplicitNodeMode(logger log.Logger, raw string) (node.NodeMode, error) {
	value := strings.ToLower(strings.TrimSpace(raw))
	bootnodeValue := value == nodeModeBootnode
	if bootnodeValue {
		if c.config.IsSet(optionNameBootnodeMode) && !c.config.GetBool(optionNameBootnodeMode) {
			logger.Warning("bootnode-mode=false is ignored with node-mode: bootnode")
		}
		c.config.Set(optionNameBootnodeMode, true)
		value = string(node.FullMode)
	}
	mode := node.NodeMode(value)
	if !mode.IsValid() {
		return "", fmt.Errorf("invalid node-mode %q: must be one of full, light, ultra-light, bootnode", raw)
	}
	if c.config.GetBool(optionNameFullNode) {
		logger.Warning("--full-node is set alongside --node-mode; --full-node is ignored")
	}
	if !bootnodeValue && mode == node.FullMode && c.config.GetBool(optionNameBootnodeMode) {
		logger.Warning("bootnode-mode is deprecated; use node-mode: bootnode instead of node-mode: full with bootnode-mode")
	}

	// An endpoint can come from blockchain-rpc-endpoint or from a chain
	// profile file, which is loaded later; a chain-profile setting counts
	// as an endpoint here and the chain backend checks it at start.
	rpcEndpointSet := len(rpcEndpoints(c.config)) > 0 || c.config.GetString(optionNameChainProfile) != ""

	switch mode {
	case node.FullMode:
		bootnode := c.config.GetBool(optionNameBootnodeMode)
		if !rpcEndpointSet {
			kind := "full node"
			if bootnode {
				kind = "bootnode"
			}
			return "", fmt.Errorf("%s requires blockchain-rpc-endpoint to be set", kind)
		}
		// A full node implies swap, chequebook and storage incentives. Bootnodes
		// are exempt: NewBee never runs the reserve or the incentives agent for
		// them, so they have no use for the implied options. Swap still starts on
		// a bootnode when explicitly enabled, and chequebook follows it.
		if !bootnode {
			c.enableImpliedOption(logger, mode, optionNameSwapEnable)
			if c.config.GetBool(optionNameSwapEnable) {
				c.enableImpliedOption(logger, mode, optionNameChequebookEnable)
			}
			c.enableImpliedOption(logger, mode, optionNameStorageIncentivesEnable)
			break
		}
		if !c.config.IsSet(optionNameStorageIncentivesEnable) {
			c.config.Set(optionNameStorageIncentivesEnable, false)
		} else if c.config.GetBool(optionNameStorageIncentivesEnable) {
			logger.Warning("storage-incentives-enable has no effect on a bootnode", "node_mode", nodeModeBootnode)
		}
	case node.LightMode:
		if !rpcEndpointSet {
			return "", errors.New("light node requires blockchain-rpc-endpoint to be set")
		}
		// Storage incentives are full-node only; override the pflag default of true when unset.
		if !c.config.IsSet(optionNameStorageIncentivesEnable) {
			c.config.Set(optionNameStorageIncentivesEnable, false)
		} else if c.config.GetBool(optionNameStorageIncentivesEnable) {
			return "", errors.New("light node cannot have storage-incentives-enable set to true")
		}
		// Light mode does not imply swap, as before node-mode. Without it the
		// node pays peers only through the free pseudosettle allowance, which
		// limits uploads and downloads.
		if !c.config.GetBool(optionNameSwapEnable) {
			logger.Info("swap is disabled, so uploads and downloads are limited to the free pseudosettle allowance; to exceed it set swap-enable=true and fund the chequebook", "node_mode", mode)
		}
	case node.UltraLightMode:
		if rpcEndpointSet {
			logger.Warning("blockchain-rpc-endpoint is ignored in ultra-light mode", "node_mode", mode)
		}
		if c.config.GetBool(optionNameSwapEnable) {
			return "", errors.New("ultra-light node cannot have swap-enable set to true")
		}
		// Storage incentives are not supported on ultra-light; override the pflag default of true when unset.
		if !c.config.IsSet(optionNameStorageIncentivesEnable) {
			c.config.Set(optionNameStorageIncentivesEnable, false)
		} else if c.config.GetBool(optionNameStorageIncentivesEnable) {
			return "", errors.New("ultra-light node cannot have storage-incentives-enable set to true")
		}
		if c.config.IsSet(optionNameChequebookEnable) && c.config.GetBool(optionNameChequebookEnable) {
			return "", errors.New("ultra-light node cannot have chequebook-enable set to true")
		}
	}

	// Chequebook requires swap. When chequebook is not explicitly configured,
	// follow swap rather than the pflag default of true.
	if !c.config.IsSet(optionNameChequebookEnable) {
		c.config.Set(optionNameChequebookEnable, c.config.GetBool(optionNameSwapEnable))
	}

	// chequebook init is gated on swap-enable in NewBee. With node-mode set the
	// implied values above never produce this combination, so it is always an
	// explicit contradiction rather than a silent no-op.
	if c.config.GetBool(optionNameChequebookEnable) && !c.config.GetBool(optionNameSwapEnable) {
		return "", errors.New("chequebook-enable requires swap-enable to be true")
	}

	return mode, nil
}

// enableImpliedOption turns on an option implied by the node mode unless the
// operator set it explicitly. An explicit false is honored and reported at Info:
// it is a deliberate choice (the legacy migration may suggest it), not a
// problem for the operator to act on.
func (c *command) enableImpliedOption(logger log.Logger, mode node.NodeMode, key string) {
	if !c.config.IsSet(key) {
		logger.Debug("enabling option implied by node-mode", "node_mode", mode, "option", key)
		c.config.Set(key, true)
		return
	}
	if !c.config.GetBool(key) {
		logger.Info("option implied by node-mode is explicitly disabled", "node_mode", mode, "option", key)
	}
}

// validateNodeModeOptions rejects options the resolved mode cannot run with, in
// both regimes. Releases before node-mode rejected the same configurations,
// the bootnode one in the start command and the others in NewBee, which keeps
// its checks for other callers. Checking here rejects the configuration before
// the node is built, with a non-zero exit status.
func (c *command) validateNodeModeOptions(mode node.NodeMode) error {
	chainEnabled := mode == node.FullMode || mode == node.LightMode
	switch {
	case c.config.GetBool(optionNameBootnodeMode) && mode != node.FullMode:
		return errors.New("boot node must be started as a full node; use node-mode: bootnode")
	case mode != node.FullMode && c.config.GetInt(optionReserveCapacityDoubling) != 0:
		return errors.New("reserve capacity doubling is only allowed for full nodes")
	case c.config.GetBool(optionNameSwapEnable) && !chainEnabled:
		return errors.New("swap is enabled but the chain backend is not; provide --blockchain-rpc-endpoint or disable swap")
	case c.config.GetBool(optionNameChequebookVerification) && (mode != node.FullMode || !chainEnabled):
		return fmt.Errorf("chequebook-verification requires full-node mode and an enabled chain backend (full_node=%t, chain_enabled=%t)",
			mode == node.FullMode, chainEnabled)
	}
	return nil
}

type program struct {
	start func()
	stop  func()
}

func (p *program) Start(s service.Service) error {
	// Start should not block. Do the actual work async.
	go p.start()
	return nil
}

func (p *program) Stop(s service.Service) error {
	p.stop()
	return nil
}

type signerConfig struct {
	signer           crypto.Signer
	publicKey        *ecdsa.PublicKey
	libp2pPrivateKey *ecdsa.PrivateKey
	pssPrivateKey    *ecdsa.PrivateKey
	session          accesscontrol.Session
}

func checkPostageSnapshotOptions(skip bool, file string) error {
	if skip && file != "" {
		return errors.New("postage-snapshot-file and skip-postage-snapshot cannot be used together")
	}
	return nil
}

func (c *command) configureSigner(cmd *cobra.Command, logger log.Logger) (config *signerConfig, err error) {
	var keystore keystore.Service
	if c.config.GetString(optionNameDataDir) == "" {
		keystore = memkeystore.New()
		logger.Warning("data directory not provided, keys are not persisted")
	} else {
		keystore = filekeystore.New(filepath.Join(c.config.GetString(optionNameDataDir), "keys"))
	}

	var signer crypto.Signer
	var password string
	var publicKey *ecdsa.PublicKey
	var session accesscontrol.Session
	if p := c.config.GetString(optionNamePassword); p != "" {
		password = p
	} else if pf := c.config.GetString(optionNamePasswordFile); pf != "" {
		b, err := os.ReadFile(pf)
		if err != nil {
			return nil, err
		}
		password = string(bytes.Trim(b, "\n"))
	} else {
		// if libp2p key exists we can assume all required keys exist
		// so prompt for a password to unlock them
		// otherwise prompt for new password with confirmation to create them
		exists, err := keystore.Exists(libp2pPKFilename)
		if err != nil {
			return nil, err
		}
		if exists {
			password, err = terminalPromptPassword(cmd, c.passwordReader, "Password")
			if err != nil {
				return nil, err
			}
		} else {
			password, err = terminalPromptCreatePassword(cmd, c.passwordReader)
			if err != nil {
				return nil, err
			}
		}
	}

	swarmPrivateKey, _, err := keystore.Key("swarm", password, crypto.EDGSecp256_K1)
	if err != nil {
		return nil, fmt.Errorf("swarm key: %w", err)
	}
	signer = crypto.NewDefaultSigner(swarmPrivateKey)
	publicKey = &swarmPrivateKey.PublicKey
	session = accesscontrol.NewDefaultSession(swarmPrivateKey)

	logger.Info("swarm public key", "public_key", hex.EncodeToString(crypto.EncodeSecp256k1PublicKey(publicKey)))

	libp2pPrivateKey, created, err := keystore.Key(libp2pPKFilename, password, crypto.EDGSecp256_R1)
	if err != nil {
		return nil, fmt.Errorf("libp2p v2 key: %w", err)
	}
	if created {
		logger.Debug("new libp2p v2 key created")
	} else {
		logger.Debug("using existing libp2p key")
	}

	pssPrivateKey, created, err := keystore.Key("pss", password, crypto.EDGSecp256_K1)
	if err != nil {
		return nil, fmt.Errorf("pss key: %w", err)
	}
	if created {
		logger.Debug("new pss key created")
	} else {
		logger.Debug("using existing pss key")
	}

	logger.Info("pss public key", "public_key", hex.EncodeToString(crypto.EncodeSecp256k1PublicKey(&pssPrivateKey.PublicKey)))

	// postinst and post scripts inside packaging/{deb,rpm} depend and parse on this log output
	overlayEthAddress, err := signer.EthereumAddress()
	if err != nil {
		return nil, err
	}
	logger.Info("using ethereum address", "address", overlayEthAddress)

	return &signerConfig{
		signer:           signer,
		publicKey:        publicKey,
		libp2pPrivateKey: libp2pPrivateKey,
		pssPrivateKey:    pssPrivateKey,
		session:          session,
	}, nil
}

// bootNodesByNetworkID returns the boot nodes of a Swarm network. They
// belong to the network, not to the chain, so they stay keyed by network ID
// whatever the chain profile says.
func bootNodesByNetworkID(networkID uint64) []string {
	switch networkID {
	case chaincfg.Mainnet.NetworkID:
		return []string{"/dnsaddr/mainnet.ethswarm.org"}
	case chaincfg.Testnet.NetworkID:
		return []string{"/dnsaddr/testnet.ethswarm.org"}
	default:
		return nil
	}
}

// removedJoinEarlyKeys are the settings of the join-early lane and of
// redistribution-use-new-contract (#1001), removed by #1008. They stay
// accepted for one release as no-ops, so that a bee.yaml that names them
// still starts; the release after that drops them.
var removedJoinEarlyKeys = []string{
	optionNameJoinEarlyContract,
	optionNameJoinEarlyWatchBlocks,
	optionNameJoinEarlyPrecedenceRounds,
	optionNameJoinEarlyContractAddress,
	optionNameJoinEarlyUntilRound,
	optionNameUseNewContract,
}

// warnRemovedJoinEarlyKeys logs one warning for each removed key that is
// set.
func warnRemovedJoinEarlyKeys(logger log.Logger, isSet func(string) bool) {
	for _, k := range removedJoinEarlyKeys {
		if isSet(k) {
			logger.Warning(k+" has no effect: the join-early lane and the two-contract play were removed (#1008); the node plays the contract of each round by itself. Remove the setting; the next release refuses it", "setting", k)
		}
	}
}
