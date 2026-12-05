# Benchmarks

The command `make bench-report BENCH_PROFILE=vps-2c4g` writes this file.

## Machine and code

| Item | Before | After |
| --- | --- | --- |
| Profile | vps-2c4g | vps-2c4g |
| Core limit | 2 | 2 |
| Memory limit | 4096 MiB, no swap | 4096 MiB, no swap |
| Code | bfbab0e + harness | working tree |
| Go | go1.27.3 | go1.27.3 |
| CPU of the test PC | AMD Ryzen 9 9900X 12-Core Processor | AMD Ryzen 9 9900X 12-Core Processor |
| Cores of the test PC | 24 | 24 |
| GOMAXPROCS | 2 | 2 |
| OS and architecture | linux/amd64 | linux/amd64 |
| Kernel | Linux 6.18.58.1-microsoft-standard-WSL2 | Linux 6.18.58.1-microsoft-standard-WSL2 |
| Dashboard page hash | 69a6bc02422e68175eb6c85c1fe86044c4244d0a98e2dbf217425ce7bcbf9457 | 69a6bc02422e68175eb6c85c1fe86044c4244d0a98e2dbf217425ce7bcbf9457 |
| Runs of each benchmark | 10 | 10 |

**These numbers come from one PC, not from a VPS.** The profile `vps-2c4g` limits each measured run to 2 CPU threads and 4096 MiB of RAM of that PC, with no swap. The CPU model, the disk, and the kernel are the values of that PC. A VPS core is often slower, and other users share it. A VPS disk is often slower too. On a VPS, the operating system uses part of the RAM, so the program gets less than the plan size. The test suite and the binary size ran with no limit. Use these numbers to compare two versions of the code. Do not use them as the speed on a VPS.

The two sides ran in turns on one machine. About 1 row in 20 can show a false Better or Worse at p ≤ 0.05.

## Hot paths

| Area | Benchmark | Metric | Before | After | Change | Result |
| --- | --- | --- | --- | --- | --- | --- |
| agent turn | `BenchmarkTurn20Rounds` | sec/op | 148.88 ms | 20.60 ms | -86.16% | Better |
| agent turn | `BenchmarkTurn20Rounds` | queries/turn | 41 | 41 | ~ | Same |
| agent turn | `BenchmarkTurn20Rounds` | rows/turn | 20420 | 1059 | -94.81% | Better |
| agent turn | `BenchmarkTurn20Rounds` | B/op | 176.91 MiB | 30.54 MiB | -82.74% | Better |
| agent turn | `BenchmarkTurn20Rounds` | allocs/op | 578769.50 | 41672.50 | -92.80% | Better |
| image memory | `BenchmarkImageMemoryKept` | sec/op | 7.02 s | 7.02 s | ~ | Same |
| dashboard | `BenchmarkDashboardStatus` | sec/op | 25.34 ms | 583.93 µs | -97.70% | Better |
| image memory | `BenchmarkImageMemoryKept` | B/op | 17.85 MiB | 17.84 MiB | ~ | Same |
| dashboard | `BenchmarkDashboardStatus` | B/op | 4.25 KiB | 4.17 KiB | -2.00% | Better |
| image memory | `BenchmarkImageMemoryKept` | allocs/op | 19230.50 | 18932 | -1.55% | Better |
| dashboard | `BenchmarkDashboardStatus` | allocs/op | 109 | 109 | ~ | Same |
| image memory | `BenchmarkImageMemoryKept` | B-kept | 14.32 MiB | 0 B | -100.00% | Better |
| checkpoints | `BenchmarkCheckpointTake` | sec/op | 267.84 ms | 267.86 ms | ~ | Same |
| checkpoints | `BenchmarkCheckpointTake` | B/op | 3.97 MiB | 3.97 MiB | ~ | Same |
| checkpoints | `BenchmarkCheckpointTake` | allocs/op | 32584 | 32585 | ~ | Same |
| dashboard | `BenchmarkSessionsPage50` | sec/op | 26.63 ms | 23.62 ms | -11.32% | Better |
| dashboard | `BenchmarkJobsPage` | sec/op | 26.52 ms | 5.28 ms | -80.09% | Better |
| dashboard | `BenchmarkSessionsPage50` | B/op | 1.31 MiB | 1.33 MiB | ~ | Same |
| dashboard | `BenchmarkJobsPage` | B/op | 144.77 KiB | 144.07 KiB | -0.48% | Better |
| dashboard | `BenchmarkSessionsPage50` | allocs/op | 18503.50 | 9215.50 | -50.20% | Better |
| dashboard | `BenchmarkJobsPage` | allocs/op | 2312 | 2309 | -0.13% | Better |
| dashboard | `BenchmarkSessionsPage50` | queries/op | 410 | 3 | -99.27% | Better |
| migration 017 | `BenchmarkSeedDBSize` | sec/op | 428.17 ms | 433.81 ms | ~ | Same |
| migration 017 | `BenchmarkSeedDBSize` | B/op | 2.86 KiB | 2.88 KiB | ~ | Same |
| migration 017 | `BenchmarkSeedDBSize` | allocs/op | 8 | 8.50 | ~ | Same |
| migration 017 | `BenchmarkSeedDBSize` | B | 135.97 MiB | 136.18 MiB | +0.16% | Worse |
| issues report | `BenchmarkIssuesReport7d` | sec/op | 8.12 s | 129.58 ms | -98.40% | Better |
| issues report | `BenchmarkIssuesReport7d` | B/op | 48.61 KiB | 45.97 KiB | ~ | Same |
| issues report | `BenchmarkIssuesReport7d` | allocs/op | 2376.50 | 2372 | -0.19% | Better |
| usage report | `BenchmarkUsageReport7d` | sec/op | 29.56 ms | 8.21 ms | -72.23% | Better |
| usage report | `BenchmarkUsageReport7d` | B/op | 5.06 KiB | 5.09 KiB | +0.59% | Worse |
| usage report | `BenchmarkUsageReport7d` | allocs/op | 110 | 112 | +1.82% | Worse |
| approval gate | `BenchmarkGateCheck` | sec/op | 2.33 ms | 2.34 ms | ~ | Same |
| approval gate | `BenchmarkGateCheck` | B/op | 185.53 KiB | 185.37 KiB | ~ | Same |
| approval gate | `BenchmarkGateCheck` | allocs/op | 1905 | 1905 | ~ | Same |
| session writes, migration 017 | `BenchmarkAppend/tool` | sec/op | 6.17 ms | 3.56 ms | -42.27% | Better |
| session writes, migration 017 | `BenchmarkAppend/assistant` | sec/op | 6.28 ms | 3.37 ms | -46.30% | Better |
| session writes, migration 017 | `BenchmarkAppend/tool` | B/op | 1.48 KiB | 1.90 KiB | +28.35% | Worse |
| session writes, migration 017 | `BenchmarkAppend/assistant` | B/op | 1.48 KiB | 1.89 KiB | +28.04% | Worse |
| session writes, migration 017 | `BenchmarkAppend/tool` | allocs/op | 24 | 33 | +37.50% | Worse |
| session writes, migration 017 | `BenchmarkAppend/assistant` | allocs/op | 25 | 34 | +36.00% | Worse |
| Telegram stream | `BenchmarkStreamDelta100KB/fast` | sec/op | 2.76 s | 2.39 s | -13.50% | Better |
| Telegram stream | `BenchmarkStreamDelta100KB/paced` | sec/op | 68.12 s | 68.11 s | ~ | Same |
| Telegram stream | `BenchmarkStreamDelta100KB/fast` | B/op | 1.83 GiB | 538.66 MiB | -71.27% | Better |
| Telegram stream | `BenchmarkStreamDelta100KB/paced` | B/op | 18.18 MiB | 10.02 MiB | -44.87% | Better |
| Telegram stream | `BenchmarkStreamDelta100KB/fast` | allocs/op | 579390 | 545844 | -5.79% | Better |
| Telegram stream | `BenchmarkStreamDelta100KB/paced` | allocs/op | 44587.50 | 42508 | -4.66% | Better |
| Telegram stream | `BenchmarkStreamDelta100KB/paced` | ms-max-blocked | 408.20 | 407.65 | ~ | Same |
| terminal | `BenchmarkTerminalLargeOutput/write` | sec/op | 474.96 ms | 5.79 ms | -98.78% | Better |
| terminal | `BenchmarkTerminalLargeOutput/capture` | sec/op | 1.63 ms | 451.32 µs | -72.24% | Better |
| terminal | `BenchmarkTerminalLargeOutput/write` | B/op | 25.33 MiB | 25.33 MiB | ~ | Same |
| terminal | `BenchmarkTerminalLargeOutput/capture` | B/op | 26.81 MiB | 8.01 MiB | -70.12% | Better |
| terminal | `BenchmarkTerminalLargeOutput/write` | allocs/op | 21 | 21 | ~ | Same |
| terminal | `BenchmarkTerminalLargeOutput/capture` | allocs/op | 11 | 6 | -45.45% | Better |

## Whole program

| Area | Value | Metric | Before | After | Change | Result |
| --- | --- | --- | --- | --- | --- | --- |
| test suite | Test suite, wall time (no limit) | s | 215.39 | 73.50 | -65.87% | Better |
| test suite | Test suite, CPU time (no limit) | s | 166.14 | 78.15 | -52.96% | Better |
| - | Startup of version | ms | 10.72 | 7.67 | -28.47% | Better |
| - | Startup of chat | ms | 14.85 | 14.64 | -1.39% | Same |
| - | Idle memory, max RSS | KiB | 38484 | 37964 | -1.35% | Same |
| - | Binary size | B | 30875808 | 30929056 | +0.17% | Same |

## What went up, and why

The test suite time includes the new tests and benchmarks of this change.

- `BenchmarkSeedDBSize` B: +0.16%. Reason: the two indexes of migration 017 use space in the file.
- `BenchmarkUsageReport7d` B/op: +0.59%. Reason: no code change explains it. The query builders make the same query text and the same argument slice as the old code. The machine section gives the rate of false results at p ≤ 0.05.
- `BenchmarkUsageReport7d` allocs/op: +1.82%. Reason: no code change explains it. The query builders make the same query text and the same argument slice as the old code. The query time went down by 72%.
- `BenchmarkAppend/tool` B/op: +28.35%. Reason: `Append` now writes the message row and `last_active` in one transaction. The transaction object and the commit use the extra memory.
- `BenchmarkAppend/assistant` B/op: +28.04%. Reason: `Append` now writes the message row and `last_active` in one transaction. The transaction object and the commit use the extra memory.
- `BenchmarkAppend/tool` allocs/op: +37.50%. Reason: the transaction of `Append` adds 9 allocations. The write time does not go up.
- `BenchmarkAppend/assistant` allocs/op: +36.00%. Reason: the transaction of `Append` adds 9 allocations. The write time does not go up.
