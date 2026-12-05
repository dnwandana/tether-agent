# Benchmarks

The command `make bench-report BENCH_PROFILE=host` writes this file.

## Machine and code

| Item | Before | After |
| --- | --- | --- |
| Profile | not recorded | not recorded |
| Core limit | no limit | no limit |
| Memory limit | no limit | no limit |
| Code | bfbab0e + harness | working tree |
| Go | go1.26.0 | go1.26.0 |
| CPU of the test PC | Test CPU 9000 | Test CPU 9000 |
| Cores of the test PC | 24 | 24 |
| GOMAXPROCS | 24 | 24 |
| OS and architecture | linux/amd64 | linux/amd64 |
| Kernel | Linux 6.6.87 | Linux 6.6.87 |
| Dashboard page hash | aaa111 | bbb222 |
| Runs of each benchmark | 10 | 10 |

**These numbers come from one PC with no limit on the cores or the RAM.** They do not show the speed on a VPS. Use them to compare two versions of the code.

The two sides ran in turns on one machine. About 1 row in 20 can show a false Better or Worse at p ≤ 0.05.

## Hot paths

| Area | Benchmark | Metric | Before | After | Change | Result |
| --- | --- | --- | --- | --- | --- | --- |
| agent turn | `BenchmarkTurn20Rounds` | sec/op | 41.20 ms | 10.50 ms | -74.51% | Better |
| agent turn | `BenchmarkTurn20Rounds` | rows/turn | 20210 | 1030 | -94.90% | Better |
| session writes, migration 017 | `BenchmarkAppend/tool` | sec/op | 8.10 ms | 4.20 ms | -48.15% | Better |
| session writes, migration 017 | `BenchmarkAppend/assistant` | sec/op | 8.00 ms | 8.25 ms | +3.13% | Worse |
| session writes, migration 017 | `BenchmarkAppend/tool` | B/op | 5.00 KiB | 5.00 KiB | ~ | Same |
| session writes, migration 017 | `BenchmarkAppend/assistant` | B/op | 2.00 KiB | 2.00 KiB | 0.00% | Same |
| image memory | `BenchmarkImageMemoryKept` | B-kept | 32.00 MiB | 1.14 MiB | -96.42% | Better |
| terminal | `BenchmarkTerminalLargeOutput/capture` | allocs/op | 0 | 0 | ? | Same |

## Whole program

| Area | Value | Metric | Before | After | Change | Result |
| --- | --- | --- | --- | --- | --- | --- |
| test suite | Test suite, wall time | s | 227.00 | 120.00 | -47.14% | Better |
| test suite | Test suite, CPU time | s | 78.00 | 76.00 | -2.56% | Same |
| - | Startup of version | ms | 4.20 | 4.30 | +2.38% | Same |
| - | Startup of chat | ms | 38.50 | 40.50 | +5.19% | Worse |
| - | Idle memory, max RSS | KiB | 42100 (over the 40 MB limit) | 30100 | -28.50% | Better |
| - | Binary size | B | 32400000 | 32500000 | +0.31% | Same |

## What went up, and why

The test suite time includes the new tests and benchmarks of this change.

- `BenchmarkAppend/assistant` sec/op: +3.13%. Reason: (write the reason here).
- Startup of chat ms: +5.19%. Reason: (write the reason here).
