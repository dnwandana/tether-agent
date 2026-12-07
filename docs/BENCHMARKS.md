# Benchmarks

The command `make bench-report BENCH_PROFILE=host` writes this file.

## Machine and code

| Item | Before | After |
| --- | --- | --- |
| Profile | host | host |
| Core limit | no limit | no limit |
| Memory limit | no limit | no limit |
| Code | d507ab8 + harness | working tree |
| Go | go1.27.3 | go1.27.3 |
| CPU of the test PC | AMD Ryzen 9 9900X 12-Core Processor | AMD Ryzen 9 9900X 12-Core Processor |
| Cores of the test PC | 24 | 24 |
| GOMAXPROCS | 24 | 24 |
| OS and architecture | linux/amd64 | linux/amd64 |
| Kernel | Linux 6.18.58.1-microsoft-standard-WSL2 | Linux 6.18.58.1-microsoft-standard-WSL2 |
| Dashboard page hash | 5db172135e62852a8826d440df517c5bb12d3305f87b0e40babc38e22253e3ea | e4492b434a4b4710c9a6c6388ecc2eebb1c853e18f3c2d036d8b42c5eca5c70d |
| Runs of each benchmark | 10 | 10 |

**These numbers come from one PC with no limit on the cores or the RAM.** They do not show the speed on a VPS. Use them to compare two versions of the code.

The two sides ran in turns on one machine. About 1 row in 20 can show a false Better or Worse at p ≤ 0.05.

## Hot paths

| Area | Benchmark | Metric | Before | After | Change | Result |
| --- | --- | --- | --- | --- | --- | --- |
| agent turn | `BenchmarkTurn20Rounds` | sec/op | 22.59 ms | 22.63 ms | ~ | Same |
| agent turn | `BenchmarkTurn20Rounds` | queries/turn | 41 | 41 | ~ | Same |
| agent turn | `BenchmarkTurn20Rounds` | rows/turn | 1059 | 1059 | ~ | Same |
| agent turn | `BenchmarkTurn20Rounds` | B/op | 31.52 MiB | 31.52 MiB | ~ | Same |
| agent turn | `BenchmarkTurn20Rounds` | allocs/op | 41774 | 41777.50 | ~ | Same |
| image memory | `BenchmarkImageMemoryKept` | sec/op | 7.02 s | 7.02 s | ~ | Same |
| dashboard | `BenchmarkDashboardStatus` | sec/op | 123.15 µs | 308.80 µs | +150.74% | Worse |
| image memory | `BenchmarkImageMemoryKept` | B/op | 18.51 MiB | 18.47 MiB | ~ | Same |
| dashboard | `BenchmarkDashboardStatus` | B/op | 4.16 KiB | 5.21 KiB | +25.14% | Worse |
| image memory | `BenchmarkImageMemoryKept` | allocs/op | 19260 | 19224.50 | ~ | Same |
| dashboard | `BenchmarkDashboardStatus` | allocs/op | 109 | 120 | +10.09% | Worse |
| image memory | `BenchmarkImageMemoryKept` | B-kept | 0 B | 0 B | ~ | Same |
| checkpoints | `BenchmarkCheckpointTake` | sec/op | 263.77 ms | 263.38 ms | ~ | Same |
| checkpoints | `BenchmarkCheckpointTake` | B/op | 3.52 MiB | 3.52 MiB | ~ | Same |
| checkpoints | `BenchmarkCheckpointTake` | allocs/op | 32530 | 32529 | ~ | Same |
| dashboard | `BenchmarkSessionsPage50` | sec/op | 24.29 ms | 24.17 ms | ~ | Same |
| dashboard | `BenchmarkJobsPage` | sec/op | 5.42 ms | 5.66 ms | +4.41% | Worse |
| dashboard | `BenchmarkSessionsPage50` | B/op | 1.41 MiB | 1.31 MiB | -7.09% | Better |
| dashboard | `BenchmarkJobsPage` | B/op | 145.60 KiB | 146.02 KiB | +0.29% | Worse |
| dashboard | `BenchmarkSessionsPage50` | allocs/op | 9219.50 | 9577.50 | +3.88% | Worse |
| dashboard | `BenchmarkJobsPage` | allocs/op | 2310 | 2311 | +0.04% | Worse |
| dashboard | `BenchmarkSessionsPage50` | queries/op | 3 | 3 | ~ | Same |
| migration 017 | `BenchmarkSeedDBSize` | sec/op | 424.25 ms | 421.24 ms | ~ | Same |
| migration 017 | `BenchmarkSeedDBSize` | B/op | 2.83 KiB | 2.84 KiB | ~ | Same |
| migration 017 | `BenchmarkSeedDBSize` | allocs/op | 7 | 7 | ~ | Same |
| migration 017 | `BenchmarkSeedDBSize` | B | 136.21 MiB | 136.21 MiB | ~ | Same |
| issues report | `BenchmarkIssuesReport7d` | sec/op | 130.96 ms | 130.94 ms | ~ | Same |
| issues report | `BenchmarkIssuesReport7d` | B/op | 45.96 KiB | 45.95 KiB | ~ | Same |
| issues report | `BenchmarkIssuesReport7d` | allocs/op | 2372 | 2372 | ~ | Same |
| usage report | `BenchmarkUsageReport7d` | sec/op | 8.55 ms | 8.54 ms | ~ | Same |
| usage report | `BenchmarkUsageReport7d` | B/op | 5.26 KiB | 5.26 KiB | ~ | Same |
| usage report | `BenchmarkUsageReport7d` | allocs/op | 113 | 113 | ~ | Same |
| approval gate | `BenchmarkGateCheck` | sec/op | 2.41 ms | 2.41 ms | ~ | Same |
| approval gate | `BenchmarkGateCheck` | B/op | 188.32 KiB | 197.22 KiB | +4.73% | Worse |
| approval gate | `BenchmarkGateCheck` | allocs/op | 1906 | 1930 | +1.26% | Worse |
| session writes, migration 017 | `BenchmarkAppend/tool` | sec/op | 4.20 ms | 4.34 ms | ~ | Same |
| session writes, migration 017 | `BenchmarkAppend/assistant` | sec/op | 4.23 ms | 4.30 ms | ~ | Same |
| session writes, migration 017 | `BenchmarkAppend/tool` | B/op | 2.05 KiB | 2.04 KiB | ~ | Same |
| session writes, migration 017 | `BenchmarkAppend/assistant` | B/op | 2.01 KiB | 2.02 KiB | ~ | Same |
| session writes, migration 017 | `BenchmarkAppend/tool` | allocs/op | 33 | 33 | ~ | Same |
| session writes, migration 017 | `BenchmarkAppend/assistant` | allocs/op | 33 | 33 | ~ | Same |
| Telegram stream | `BenchmarkStreamDelta100KB/fast` | sec/op | 2.56 s | 2.62 s | ~ | Same |
| Telegram stream | `BenchmarkStreamDelta100KB/paced` | sec/op | 67.92 s | 67.98 s | ~ | Same |
| Telegram stream | `BenchmarkStreamDelta100KB/fast` | B/op | 568.19 MiB | 568.19 MiB | ~ | Same |
| Telegram stream | `BenchmarkStreamDelta100KB/paced` | B/op | 10.76 MiB | 10.88 MiB | ~ | Same |
| Telegram stream | `BenchmarkStreamDelta100KB/fast` | allocs/op | 558654.50 | 558830 | ~ | Same |
| Telegram stream | `BenchmarkStreamDelta100KB/paced` | allocs/op | 42851 | 42878 | ~ | Same |
| Telegram stream | `BenchmarkStreamDelta100KB/paced` | ms-max-blocked | 405.95 | 407.85 | ~ | Same |
| terminal | `BenchmarkTerminalLargeOutput/write` | sec/op | 6.71 ms | 6.66 ms | ~ | Same |
| terminal | `BenchmarkTerminalLargeOutput/capture` | sec/op | 611.36 µs | 614.91 µs | ~ | Same |
| terminal | `BenchmarkTerminalLargeOutput/write` | B/op | 25.33 MiB | 25.33 MiB | +0.00% | Worse |
| terminal | `BenchmarkTerminalLargeOutput/capture` | B/op | 8.01 MiB | 8.01 MiB | +0.00% | Worse |
| terminal | `BenchmarkTerminalLargeOutput/write` | allocs/op | 22 | 22 | ~ | Same |
| terminal | `BenchmarkTerminalLargeOutput/capture` | allocs/op | 6 | 6 | ~ | Same |

## Whole program

| Area | Value | Metric | Before | After | Change | Result |
| --- | --- | --- | --- | --- | --- | --- |
| test suite | Test suite, wall time | s | 73.50 | 75.10 | +2.18% | Same |
| test suite | Test suite, CPU time | s | 93.24 | 99.58 | +6.80% | Worse |
| - | Startup of version | ms | 9.79 | 10.04 | +2.58% | Same |
| - | Startup of chat | ms | 17.57 | 17.17 | -2.25% | Same |
| - | Idle memory, max RSS | KiB | 39636 | 39688 | +0.13% | Same |
| - | Binary size | B | 31076512 | 31105184 | +0.09% | Same |

## What went up, and why

The test suite time includes the new tests and benchmarks of this change.

- `BenchmarkDashboardStatus` sec/op: +150.74%. Reason: The status bar now reads the spend with `obs.SpendSince`, like `/brief`. That query skips the rows that a fork copied, so it looks up the session of each assistant row of the last 24 hours. A fork no longer counts a call two times.
- `BenchmarkDashboardStatus` B/op: +25.14%. Reason: The same change. `obs.SpendSince` builds its query and its arguments on each call.
- `BenchmarkDashboardStatus` allocs/op: +10.09%. Reason: The same change. `obs.SpendSince` builds its query and its arguments on each call.
- `BenchmarkJobsPage` sec/op: +4.41%. Reason: The cost query of each job now skips the rows with no model, with the same rule as the status bar. The change is small, and the noise of a run with no limit can cause a part of it.
- `BenchmarkJobsPage` B/op: +0.29%. Reason: The same change to the cost query of each job.
- `BenchmarkSessionsPage50` allocs/op: +3.88%. Reason: Each session row now has the title of its parent, so the scan reads one more column. The bytes of each page went down by 7%.
- `BenchmarkJobsPage` allocs/op: +0.04%. Reason: The same change to the cost query of each job.
- `BenchmarkGateCheck` B/op: +4.73%. Reason: `Check` now runs through `security.Classify`, which builds one result value for each command. The time of each check did not change.
- `BenchmarkGateCheck` allocs/op: +1.26%. Reason: The same change to `Check`.
- `BenchmarkTerminalLargeOutput/write` B/op: +0.00%. Reason: The change is less than 0.01%. The test shows a difference because all runs give almost the same value. It is not a real change.
- `BenchmarkTerminalLargeOutput/capture` B/op: +0.00%. Reason: The change is less than 0.01%. The test shows a difference because all runs give almost the same value. It is not a real change.
- Test suite, CPU time s: +6.80%. Reason: This change adds tests, for example the tests of the gate classes, the checkpoint triggers, and the file locks.
