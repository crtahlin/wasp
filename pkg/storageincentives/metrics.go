// Copyright 2022 The Swarm Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package storageincentives

import (
	m "github.com/ethersphere/bee/v2/pkg/metrics"
	"github.com/prometheus/client_golang/prometheus"
)

type metrics struct {
	// phase gauge and counter
	CurrentPhase            prometheus.Gauge
	RevealPhase             prometheus.Counter
	CommitPhase             prometheus.Counter
	ClaimPhase              prometheus.Counter
	Winner                  prometheus.Counter
	NeighborhoodSelected    prometheus.Counter
	SampleDuration          prometheus.Gauge
	Round                   prometheus.Gauge
	Enabled                 prometheus.Gauge
	InsufficientFundsToPlay prometheus.Counter
	SkippedWhileEvicting    prometheus.Counter
	SkippedRadiusIncrease   prometheus.Counter
	PlayedAfterDecrease     prometheus.Counter

	// total calls to chain backend
	BackendCalls  prometheus.Counter
	BackendErrors prometheus.Counter

	// metrics for err processing
	ErrReveal         prometheus.Counter
	ErrCommit         prometheus.Counter
	ErrClaim          prometheus.Counter
	ErrWinner         prometheus.Counter
	ErrCheckIsPlaying prometheus.Counter
	// PlayCheckRetries counts play checks asked again after a failure, and
	// PlayCheckRecovered the checks that succeeded after a retry (#773).
	PlayCheckRetries   prometheus.Counter
	PlayCheckRecovered prometheus.Counter
	// WinnerCheckRetries counts winner checks asked again after a failure,
	// and WinnerCheckRecovered the checks that succeeded after a retry
	// (#855).
	WinnerCheckRetries   prometheus.Counter
	WinnerCheckRecovered prometheus.Counter
	// RoundMismatch counts commits skipped because the round the node computed
	// disagreed with the contract's (#540).
	RoundMismatch prometheus.Counter
	// CommitRoundWaits counts reads of the contract's round repeated
	// because the contract still reported the previous round, and
	// CommitRoundCaughtUp the waits that ended with the contract on the
	// node's round (#838).
	CommitRoundWaits    prometheus.Counter
	CommitRoundCaughtUp prometheus.Counter
	// SkippedBlockedNonce counts commits and claims not signed because a
	// nonce of the node is blocked (#819), by phase.
	SkippedBlockedNonce *prometheus.CounterVec
	// StaleRoundData counts round data from another numbering or history
	// of the chain that a commit check found, once per round and kind
	// (#933).
	StaleRoundData *prometheus.CounterVec
	// ClaimPriceAdjusted counts claims not sent because the shared
	// PriceOracle answered PriceAlreadyAdjusted(), by contract: "current"
	// for the main play (#1001); the join-early lane's "early" went with
	// the lane (#1008).
	ClaimPriceAdjusted *prometheus.CounterVec

	// Counts persisted in the state store across restarts (#725): a stop
	// knows its outcome only after /metrics is gone.
	StopWaitedForReveal prometheus.Gauge
	RevealMissedOnStop  prometheus.Gauge
	RevealAfterRestart  prometheus.Gauge
}

func newMetrics() metrics {
	subsystem := metricsSubsystem

	return metrics{
		CurrentPhase: prometheus.NewGauge(prometheus.GaugeOpts{
			Namespace: m.Namespace,
			Subsystem: subsystem,
			Name:      "current_phase",
			Help:      "Enum value of the current phase.",
		}),
		RevealPhase: prometheus.NewCounter(prometheus.CounterOpts{
			Namespace: m.Namespace,
			Subsystem: subsystem,
			Name:      "reveal_phases",
			Help:      "Count of reveal phases entered.",
		}),
		CommitPhase: prometheus.NewCounter(prometheus.CounterOpts{
			Namespace: m.Namespace,
			Subsystem: subsystem,
			Name:      "commit_phases",
			Help:      "Count of commit phases entered.",
		}),
		InsufficientFundsToPlay: prometheus.NewCounter(prometheus.CounterOpts{
			Namespace: m.Namespace,
			Subsystem: subsystem,
			Name:      "insufficient_funds_to_play",
			Help:      "Count of games skipped due to insufficient balance to participate.",
		}),
		SkippedBlockedNonce: prometheus.NewCounterVec(prometheus.CounterOpts{
			Namespace: m.Namespace,
			Subsystem: subsystem,
			Name:      "skipped_blocked_nonce_total",
			Help:      "Commits and claims not signed because a pending transaction of the node is blocked and would hold them past their phase (wasp #819), by phase.",
		}, []string{"phase"}),
		StaleRoundData: prometheus.NewCounterVec(prometheus.CounterOpts{
			Namespace: m.Namespace,
			Subsystem: subsystem,
			Name:      "stale_round_data_total",
			Help:      "Rounds in which the commit check found stored round data that does not match the contract's round anchor, once per round and kind: sample (a sample taken against another anchor, not committed), sample_unverified (a sample from before a restart or step back whose anchor could not be read, not committed), commit_key (a commit key made against another anchor with no commit on chain, removed), commit_key_kept (such a key kept because its commit may be on chain) (wasp #933).",
		}, []string{"kind"}),
		ClaimPriceAdjusted: prometheus.NewCounterVec(prometheus.CounterOpts{
			Namespace: m.Namespace,
			Subsystem: subsystem,
			Name:      "claim_price_adjusted_total",
			Help:      "Claims not sent because the shared PriceOracle answered PriceAlreadyAdjusted(): a claim on another contract took the round's price adjustment, by contract (current; wasp #1001).",
		}, []string{"contract"}),
		SkippedWhileEvicting: prometheus.NewCounter(prometheus.CounterOpts{
			Namespace: m.Namespace,
			Subsystem: subsystem,
			Name:      "skipped_while_evicting",
			Help:      "Selected rounds skipped because the node had been evicting from its reserve for at least a minute (wasp #649).",
		}),
		SkippedRadiusIncrease: prometheus.NewCounter(prometheus.CounterOpts{
			Namespace: m.Namespace,
			Subsystem: subsystem,
			Name:      "skipped_radius_increase_total",
			Help:      "Selected rounds skipped because the storage radius increased between reading the round's depth and the end of the sample (wasp #658).",
		}),
		PlayedAfterDecrease: prometheus.NewCounter(prometheus.CounterOpts{
			Namespace: m.Namespace,
			Subsystem: subsystem,
			Name:      "played_after_radius_decrease_total",
			Help:      "Selected rounds played although the storage radius decreased while the sample was taken; a decrease cannot change the sampled range (wasp #658).",
		}),
		ClaimPhase: prometheus.NewCounter(prometheus.CounterOpts{
			Namespace: m.Namespace,
			Subsystem: subsystem,
			Name:      "claim_phases",
			Help:      "Count of claim phases entered.",
		}),
		Winner: prometheus.NewCounter(prometheus.CounterOpts{
			Namespace: m.Namespace,
			Subsystem: subsystem,
			Name:      "winner",
			Help:      "Count of won rounds.",
		}),
		NeighborhoodSelected: prometheus.NewCounter(prometheus.CounterOpts{
			Namespace: m.Namespace,
			Subsystem: subsystem,
			Name:      "neighborhood_selected",
			Help:      "Count of the neighborhood being selected.",
		}),
		SampleDuration: prometheus.NewGauge(prometheus.GaugeOpts{
			Namespace: m.Namespace,
			Subsystem: subsystem,
			Name:      "reserve_sample_duration",
			Help:      "Time taken to produce a reserve sample.",
		}),
		Round: prometheus.NewGauge(prometheus.GaugeOpts{
			Namespace: m.Namespace,
			Subsystem: subsystem,
			Name:      "round",
			Help:      "Current round calculated from the block height.",
		}),
		Enabled: prometheus.NewGauge(prometheus.GaugeOpts{
			Namespace: m.Namespace,
			Subsystem: subsystem,
			Name:      "redistribution_enabled",
			Help:      "Whether the node will commit in new redistribution rounds (1 enabled, 0 disabled).",
		}),

		// total call
		BackendCalls: prometheus.NewCounter(prometheus.CounterOpts{
			Namespace: m.Namespace,
			Subsystem: subsystem,
			Name:      "backend_calls",
			Help:      "total chain backend calls",
		}),
		BackendErrors: prometheus.NewCounter(prometheus.CounterOpts{
			Namespace: m.Namespace,
			Subsystem: subsystem,
			Name:      "backend_errors",
			Help:      "total chain backend errors",
		}),

		// phase errors
		ErrReveal: prometheus.NewCounter(prometheus.CounterOpts{
			Namespace: m.Namespace,
			Subsystem: subsystem,
			Name:      "reveal_phase_errors",
			Help:      "total reveal phase errors while processing",
		}),
		RoundMismatch: prometheus.NewCounter(prometheus.CounterOpts{
			Namespace: m.Namespace,
			Subsystem: subsystem,
			Name:      "round_mismatch_total",
			Help:      "Number of commits skipped because the node's round disagreed with the contract's.",
		}),
		CommitRoundWaits: prometheus.NewCounter(prometheus.CounterOpts{
			Namespace: m.Namespace,
			Subsystem: subsystem,
			Name:      "commit_round_waits",
			Help:      "Reads of the contract's round repeated before a commit because the contract still reported the previous round (wasp #838).",
		}),
		CommitRoundCaughtUp: prometheus.NewCounter(prometheus.CounterOpts{
			Namespace: m.Namespace,
			Subsystem: subsystem,
			Name:      "commit_round_caught_up",
			Help:      "Commit waits that ended with the contract on the node's round.",
		}),
		ErrCommit: prometheus.NewCounter(prometheus.CounterOpts{
			Namespace: m.Namespace,
			Subsystem: subsystem,
			Name:      "commit_phase_errors",
			Help:      "total commit phase errors while processing",
		}),
		ErrClaim: prometheus.NewCounter(prometheus.CounterOpts{
			Namespace: m.Namespace,
			Subsystem: subsystem,
			Name:      "claim_phase_errors",
			Help:      "total claim phase errors while processing",
		}),
		ErrWinner: prometheus.NewCounter(prometheus.CounterOpts{
			Namespace: m.Namespace,
			Subsystem: subsystem,
			Name:      "win_phase_errors",
			Help:      "total win phase while processing",
		}),
		ErrCheckIsPlaying: prometheus.NewCounter(prometheus.CounterOpts{
			Namespace: m.Namespace,
			Subsystem: subsystem,
			Name:      "is_playing_errors",
			Help:      "total neighborhood selected errors while processing",
		}),
		PlayCheckRetries: prometheus.NewCounter(prometheus.CounterOpts{
			Namespace: m.Namespace,
			Subsystem: subsystem,
			Name:      "play_check_retries",
			Help:      "Play checks asked again after an error that may pass a block later.",
		}),
		PlayCheckRecovered: prometheus.NewCounter(prometheus.CounterOpts{
			Namespace: m.Namespace,
			Subsystem: subsystem,
			Name:      "play_check_recovered",
			Help:      "Play checks that succeeded after at least one retry.",
		}),
		WinnerCheckRetries: prometheus.NewCounter(prometheus.CounterOpts{
			Namespace: m.Namespace,
			Subsystem: subsystem,
			Name:      "winner_check_retries",
			Help:      "Winner checks asked again after an error that may pass a block later (wasp #855).",
		}),
		WinnerCheckRecovered: prometheus.NewCounter(prometheus.CounterOpts{
			Namespace: m.Namespace,
			Subsystem: subsystem,
			Name:      "winner_check_recovered",
			Help:      "Winner checks that succeeded after at least one retry.",
		}),
		StopWaitedForReveal: prometheus.NewGauge(prometheus.GaugeOpts{
			Namespace: m.Namespace,
			Subsystem: subsystem,
			Name:      "stop_waited_for_reveal",
			Help:      "Stops that waited for a pending storage-lottery reveal, over the node's lifetime.",
		}),
		RevealMissedOnStop: prometheus.NewGauge(prometheus.GaugeOpts{
			Namespace: m.Namespace,
			Subsystem: subsystem,
			Name:      "reveal_missed_on_stop",
			Help:      "Stops whose wait ended without the reveal mined, over the node's lifetime.",
		}),
		RevealAfterRestart: prometheus.NewGauge(prometheus.GaugeOpts{
			Namespace: m.Namespace,
			Subsystem: subsystem,
			Name:      "reveal_after_restart",
			Help:      "Reveals mined for a commit made before the last start, over the node's lifetime.",
		}),
	}
}

// TODO: register metric
func (a *Agent) Metrics() []prometheus.Collector {
	collectors := m.PrometheusCollectorsFromFields(a.metrics)
	if a.revealer != nil {
		collectors = append(collectors, a.revealer.Metrics()...)
	}
	if a.rounds != nil {
		collectors = append(collectors, a.rounds.Metrics()...)
	}
	return collectors
}

// revealerMetrics are the Revealer's own collectors, registered with the
// agent's.
type revealerMetrics struct {
	// RevealOwedBehindBlockedNonce is 1 while a reveal is owed and a
	// blocked transaction of the node has a lower nonce (wasp #819).
	RevealOwedBehindBlockedNonce prometheus.Gauge
	// RevealNotOwed counts rounds whose commit cannot be on chain, so no
	// reveal was sent: a commit not mined in the commit phase, or one
	// whose newest receipt reverted (wasp #845).
	RevealNotOwed prometheus.Counter
	// LateLotteryCancellations counts lottery transactions cancelled
	// because their phase was over, by phase (wasp #845).
	LateLotteryCancellations *prometheus.CounterVec
	// RevealLastChanceSends counts reveals sent with the fallback gas
	// limit although their gas estimate kept reverting (wasp #851).
	RevealLastChanceSends prometheus.Counter
	// FirstBlockReveals counts first-block reveal attempts, by result
	// (wasp #1060).
	FirstBlockReveals *prometheus.CounterVec
	// RevealMinedOffset is the block offset in the round at which the
	// node's reveal was mined (wasp #1060).
	RevealMinedOffset prometheus.Histogram
}

func newRevealerMetrics() revealerMetrics {
	return revealerMetrics{
		RevealOwedBehindBlockedNonce: prometheus.NewGauge(prometheus.GaugeOpts{
			Namespace: m.Namespace,
			Subsystem: metricsSubsystem,
			Name:      "reveal_owed_behind_blocked_nonce",
			Help:      "1 while a reveal is owed and a blocked pending transaction with a lower nonce holds it back; a missed reveal freezes the stake (wasp #819).",
		}),
		RevealNotOwed: prometheus.NewCounter(prometheus.CounterOpts{
			Namespace: m.Namespace,
			Subsystem: metricsSubsystem,
			Name:      "reveal_not_owed",
			Help:      "Rounds with a commit key whose commit cannot be on chain, so no reveal was sent: not mined in the commit phase, or its newest receipt reverted (wasp #845).",
		}),
		LateLotteryCancellations: prometheus.NewCounterVec(prometheus.CounterOpts{
			Namespace: m.Namespace,
			Subsystem: metricsSubsystem,
			Name:      "late_lottery_cancellations",
			Help:      "Lottery transactions still pending after their phase, cancelled with a zero-value transfer to the node's own address, by phase (wasp #845).",
		}, []string{"phase"}),
		RevealLastChanceSends: prometheus.NewCounter(prometheus.CounterOpts{
			Namespace: m.Namespace,
			Subsystem: metricsSubsystem,
			Name:      "reveal_last_chance_sends",
			Help:      "Reveals sent once with the fallback gas limit close to the claim phase because their gas estimate kept reverting (wasp #851).",
		}),
		FirstBlockReveals: prometheus.NewCounterVec(prometheus.CounterOpts{
			Namespace: m.Namespace,
			Subsystem: "storageincentives",
			Name:      "first_block_reveal",
			Help:      "Reveals sent when the last block of the commit phase was seen, so that they land in the first block of the reveal phase, by result: sent, head_missed, not_owed, error, stopped (wasp #1060).",
		}, []string{"result"}),
		RevealMinedOffset: prometheus.NewHistogram(prometheus.HistogramOpts{
			Namespace: m.Namespace,
			Subsystem: "storageincentives",
			Name:      "reveal_mined_offset",
			Help:      "Block offset in the round at which the node's reveal was mined; the reveal phase of a 152-block round starts at offset 38 (wasp #1060).",
			Buckets:   []float64{38, 39, 40, 41, 42, 43, 45, 50, 60, 75},
		}),
	}
}

// Metrics returns the Revealer's collectors.
func (r *Revealer) Metrics() []prometheus.Collector {
	return append(m.PrometheusCollectorsFromFields(r.metrics), r.order.Metrics()...)
}

// metricsSubsystem is the Prometheus subsystem of the storage incentives
// metrics.
const metricsSubsystem = "storageincentives"
