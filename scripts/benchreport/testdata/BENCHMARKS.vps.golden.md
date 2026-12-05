# Benchmarks

The command `make bench-report BENCH_PROFILE=vps-2c4g` writes this file.

## Machine and code

| Item | Before | After |
| --- | --- | --- |
| Profile | vps-2c4g | vps-2c4g |
| Core limit | 2 | 2 |
| Memory limit | 4096 MiB, no swap | 4096 MiB, no swap |
| Code | bfbab0e + harness | working tree |
| Go | go1.26.0 | go1.26.0 |
| CPU of the test PC | Test CPU 9000 | Test CPU 9000 |
| Cores of the test PC | 24 | 24 |
| GOMAXPROCS | 2 | 2 |
| OS and architecture | linux/amd64 | linux/amd64 |
| Kernel | Linux 6.6.87 | Linux 6.6.87 |
| Dashboard page hash | aaa111 | bbb222 |
| Runs of each benchmark | 10 | 10 |

**These numbers come from one PC, not from a VPS.** The profile `vps-2c4g` limits each measured run to 2 CPU threads and 4096 MiB of RAM of that PC, with no swap. The CPU model, the disk, and the kernel are the values of that PC. A VPS core is often slower, and other users share it. A VPS disk is often slower too. On a VPS, the operating system uses part of the RAM, so the program gets less than the plan size. The test suite and the binary size ran with no limit. Use these numbers to compare two versions of the code. Do not use them as the speed on a VPS.

The two sides ran in turns on one machine. About 1 row in 20 can show a false Better or Worse at p ≤ 0.05.

## Hot paths

| Area | Benchmark | Metric | Before | After | Change | Result |
| --- | --- | --- | --- | --- | --- | --- |
| agent turn | `BenchmarkTurn20Rounds` | sec/op | 82.40 ms | 21.00 ms | -74.51% | Better |
| Telegram stream | `BenchmarkStreamDelta100KB/paced` | sec/op | 67.60 s | 67.50 s | ~ | Same |

- Stopped by the memory limit: internal/telegram on the before side, run 3.

## Whole program

| Area | Value | Metric | Before | After | Change | Result |
| --- | --- | --- | --- | --- | --- | --- |
| test suite | Test suite, wall time (no limit) | s | 227.00 | 120.00 | -47.14% | Better |
| test suite | Test suite, CPU time (no limit) | s | 78.00 | 76.00 | -2.56% | Same |
| - | Startup of version | ms | — (stopped by the memory limit) | 5.10 | — | — |
| - | Startup of chat | ms | — (stopped by the memory limit) | 120.50 (over the 100 ms limit) | — | — |
| - | Idle memory, max RSS | KiB | — (stopped by the memory limit) | 39000 (the soak failed) | — | — |
| - | Binary size | B | 32400000 | 32500000 | +0.31% | Same |

## What went up, and why

The test suite time includes the new tests and benchmarks of this change.

No row went up.
