#!/usr/bin/env python3
"""Replays the block-time measurement of pkg/transaction/wrapped over
recorded block headers, for measurement C of spec.md: the window value as
origin/main computes it, and the span value as the spec's section 2
computes it. Python 3 standard library only.

  replay.py check                 replay the sequences of tests 1 and 4 of
                                  span_test.go and compare with the values
                                  those tests assert
  replay.py report TSV...         one table row per recorded range
                                  (fetch_headers.py output)

Model, as the spec states it for this measurement:
- A block is visible from its header timestamp on. A caller reads the
  block number at every whole second, so a refresh happens at the first
  whole second at which the estimate from the last anchor reaches
  block-sync-interval (10) blocks, exactly as wrapped.go decides it.
- Durations are whole nanoseconds and divided as Go divides them.
- The value in use is sampled every 60 s: on origin/main the last window
  value measured, with the change the last span value; the configured 5 s
  until the first measurement.
- Samples from the first 10 minutes of a range are left out, so the span
  is full in every sample of both series.
"""
import bisect
import statistics
import sys

NS = 1_000_000_000
BLOCK_TIME = 5 * NS          # the configured fallback, as on Gnosis
SYNC_INTERVAL = 10           # block-sync-interval default
MAX_AVG = 30 * NS            # maxAverageBlockTime
MIN_SPAN = 2 * NS            # minMeasureSpan
MEASURE_MARKS = 32           # measureMarks
MEASURE_SPAN = 300 * NS      # measureSpan
MAX_SPAN_MARKS = 1024        # maxSpanMarks
WARMUP = 600                 # seconds of samples left out
SAMPLE = 60                  # seconds between samples


class Backend:
    def __init__(self):
        self.anchor = None       # (number, ts_ns, block_time_ns)
        self.marks = []          # today's list of 32 headers
        self.span_marks = []
        self.window = 0          # last measured window value
        self.span = 0            # last span value
        self.refreshes = []      # (t, number, window, span) after each refresh

    def elapsed_blocks(self, now_ns):
        n, ts, bt = self.anchor
        if now_ns < ts:
            return 0
        return (now_ns - ts) // (bt or BLOCK_TIME)

    def span_base(self, n, ts):
        for m in reversed(self.marks):
            if m[0] < n and ts - m[1] >= MIN_SPAN:
                return m
        return None

    def measure_window(self, n, ts):
        """computeAverageBlockTime of wrapped.go: (value, measured, stalled)."""
        if self.anchor is None:
            return BLOCK_TIME, False, False
        pn, pts, _ = self.anchor
        if pn == 0 or n <= pn or ts <= pts:
            return BLOCK_TIME, False, False
        base = (pn, pts)
        if ts - pts < MIN_SPAN:
            base = self.span_base(n, ts)
            if base is None:
                return BLOCK_TIME, False, False
        v = (ts - base[1]) // (n - base[0])
        if v > MAX_AVG:
            return MAX_AVG, False, True
        return v, True, False

    def span_value(self, n, ts):
        base = None
        for m in self.span_marks:
            if m[0] >= n:
                continue
            if base is None or ts - m[1] >= MEASURE_SPAN:
                base = m
        if base is None or ts - base[1] < MIN_SPAN:
            return None
        v = (ts - base[1]) // (n - base[0])
        return None if v > MAX_AVG else v

    def refresh(self, t, n, ts):
        value, measured, stalled = self.measure_window(n, ts)
        prev_n = self.anchor[0] if self.anchor else 0
        self.marks = (self.marks + [(n, ts)])[-MEASURE_MARKS:]
        if measured:
            self.window = value
            s = self.span_value(n, ts)
            if s is not None:
                self.span = s
        if stalled or n < prev_n:
            self.span_marks = []
        if not (self.span_marks and self.span_marks[-1][0] == n):
            self.span_marks.append((n, ts))
            drop = 0
            while len(self.span_marks) - drop >= 2 and ts - self.span_marks[drop + 1][1] >= MEASURE_SPAN:
                drop += 1
            drop += max(0, len(self.span_marks) - drop - MAX_SPAN_MARKS)
            self.span_marks = self.span_marks[drop:]
        self.anchor = (n, ts, value)
        self.refreshes.append((t, n, self.window, self.span))


def replay(blocks, until=None, sample_every=SAMPLE):
    """blocks: sorted (number, timestamp in s). Returns the backend and the
    samples (t, window value in use, span value in use)."""
    times = [b[1] for b in blocks]
    start, end = blocks[0][1], until if until is not None else blocks[-1][1]
    b = Backend()
    samples = []
    for t in range(start, end + 1):
        i = bisect.bisect_right(times, t) - 1
        n, ts = blocks[i]
        if b.anchor is None or b.elapsed_blocks(t * NS) >= SYNC_INTERVAL:
            b.refresh(t, n, ts * NS)
        if (t - start) % sample_every == 0:
            samples.append((t, b.window or BLOCK_TIME, b.span or BLOCK_TIME))
    return b, samples


def check():
    ok = True
    # test 1: 5 s blocks from 0, the slot at 425 s missed
    seq = [(1000 + i - (1 if s > 425 else 0), s) for i, s in enumerate(range(0, 500, 5)) if s != 425]
    b, _ = replay(seq, until=450)
    t, n, w, s = b.refreshes[-1]
    print(f"test 1: refresh at {t} s: window {w} ns (test: 5555555555), span {s} ns (test: {300 * NS // 59})")
    ok &= t == 450 and w == 50 * NS // 9 and s == 300 * NS // 59
    # test 4: 5 s blocks to 600 s, then 2 s blocks; 4 s at 50 s after
    five = [(1000 + i, s) for i, s in enumerate(range(0, 601, 5))]
    two = [(five[-1][0] + 1 + i, s) for i, s in enumerate(range(602, 1400, 2))]
    b, _ = replay(five + two, until=1400)
    at = {r[0]: r for r in b.refreshes}
    print(f"test 4: span at 650 s: {at[650][3]} ns (test: 4000000000); at 950 s: {at[950][3]} ns (test: 2000000000)")
    ok &= at[650][3] == 4 * NS and all(r[3] == 2 * NS for r in b.refreshes if r[0] >= 950)
    print("replay matches the tests" if ok else "REPLAY DOES NOT MATCH THE TESTS")
    return ok


def stats(values, mean_header):
    mean = statistics.fmean(values)
    sd = statistics.pstdev(values) / mean
    jump = max(abs(b - a) for a, b in zip(values, values[1:])) / mean
    groups = [values[i:i + 3] for i in range(len(values) - 2)]
    over = sum(1 for g in groups if (max(g) - min(g)) / min(g) > 0.05) / len(groups)
    return mean, sd, jump, over, (mean - mean_header) / mean_header, min(values), max(values)


def report(paths):
    print("| Range | Blocks | Missed slots | Header mean (s) | Value | Sample mean (s) | Smallest to largest (s) | Mean vs header | Std dev / mean | Largest step / mean | Groups of 3 over 5 % |")
    print("|---|---|---|---|---|---|---|---|---|---|---|")
    for p in paths:
        blocks = [tuple(int(x) for x in line.split("\t")) for line in open(p) if line.strip()]
        gaps = [b[1] - a[1] for a, b in zip(blocks, blocks[1:])]
        missed = sum(g // 5 - 1 for g in gaps if g > 5)
        mean_header = (blocks[-1][1] - blocks[0][1]) / (blocks[-1][0] - blocks[0][0])
        _, samples = replay(blocks)
        samples = [s for s in samples if s[0] - blocks[0][1] >= WARMUP]
        for name, k in (("window (main)", 1), ("span (change)", 2)):
            v = [s[k] / NS for s in samples]
            mean, sd, jump, over, off, lo, hi = stats(v, mean_header)
            print(f"| {p.split('/')[-1]} | {len(blocks)} | {missed} | {mean_header:.4f} | {name} | {mean:.4f} | {lo:.3f} to {hi:.3f} | {100 * off:+.2f} % | {100 * sd:.2f} % | {100 * jump:.2f} % | {100 * over:.1f} % ({len(v) - 2} groups) |")


def main(argv):
    if len(argv) >= 2 and argv[1] == "check":
        return 0 if check() else 1
    if len(argv) >= 3 and argv[1] == "report":
        report(argv[2:])
        return 0
    print(__doc__)
    return 2


if __name__ == "__main__":
    sys.exit(main(sys.argv))
