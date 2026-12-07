# Benchmarks

This page shows how to measure the speed and the memory of Tether Agent with the limits of a small VPS. It is a guide for a developer who changes the code.

The benchmarks measure two groups:

- The Go benchmarks of the hot paths. These are the `Benchmark*` functions in the `*_bench_test.go` files.
- The whole program:
  - the startup of `tether version` and `tether chat` (limit 100 ms);
  - the idle memory of the gateway in the soak test (max RSS, limit 40 MB);
  - the wall time and the CPU time of the test suite;
  - the binary size.

`make bench-compare` runs the benchmarks on two versions of the code. The "before" side is `d507ab8`. The "after" side is the working tree. The report of `bfbab0e` stays in docs/BENCHMARKS.md as a record. `make bench-report` writes the report. The report is [docs/BENCHMARKS.md](https://github.com/dnwandana/tether-agent/blob/main/docs/BENCHMARKS.md).

A profile limits the cores and the RAM of the PC that runs the benchmarks. The numbers come from one PC, not from a VPS.

## The profiles

| Profile | Cores | RAM (MiB) |
|---|---|---|
| `host` | 0 (no limit) | 0 (no limit) |
| `vps-1c512m` | 1 | 512 |
| `vps-1c1g` | 1 | 1024 |
| `vps-1c2g` | 1 | 2048 |
| `vps-2c2g` | 2 | 2048 |
| `vps-2c4g` | 2 | 4096 |
| `vps-4c8g` | 4 | 8192 |

The default is `vps-2c4g`. `BENCH_PROFILE=host` uses the full PC. `make bench-profiles` shows the profiles.

A profile name must match a row exactly. An unknown name stops the run before the first build.

The names follow common VPS plans. They are not a minimum hardware requirement of Tether Agent.

## How a profile limits a run

- **The cores.** `taskset` puts each measured run on the last N CPUs of the PC, not on CPU 0 and up. CPU 0 often takes more interrupts than the other CPUs.
- **The RAM.** A `systemd-run --user` scope sets `MemoryMax` to the RAM of the profile and `MemorySwapMax=0`, so the run has no swap. An OOM kill stops one step. The run records the stop and goes on.
- **The builds.** All builds run with no limit. These are the test binaries, the `tether` binary, the soak helper, and the seeded test database. Only the measured runs use the scope. These are each run of a benchmark binary, the startup test, and the soak. The test suite and the binary size run with no limit.
- **GOMAXPROCS.** Go takes `GOMAXPROCS` from the CPU mask, as on a VPS. The scope removes `GOMAXPROCS` and `GOMEMLIMIT` from the environment.
- **Threads.** On a PC with two threads for each core, a 2-core profile gets the two threads of one core. A VPS provider counts one thread as one vCPU.

## What a profile does not copy

- The CPU model: the run uses the CPU of the PC.
- The speed of a shared vCPU: a VPS core is often slower, and other users share it.
- The disk: a VPS disk is often slower.
- The kernel: the run uses the kernel of the PC.
- The RAM that the operating system of a VPS uses: on a VPS, the program gets less than the plan size.

Use the numbers to compare two versions of the code. Do not use them as the speed on a VPS.

## What you need

A `vps-*` profile needs all of these items. The run checks them in this order, before the first build:

1. Linux.
2. `taskset` and `systemd-run` in `PATH`.
3. A running user manager. `systemctl --user is-system-running` prints `running` or `degraded`.
4. The `memory` controller in the user manager.
5. Enough CPU threads for the cores of the profile.
6. More RAM than the RAM of the profile.
7. Swap accounting in the kernel. The last check starts a real scope and reads the limits back.

The first missing item stops the run with one line. The line names the item and the fix. Each line ends with this text: `Set BENCH_PROFILE=host to run with no limit.`

A `vps-*` profile never falls back to `host`.

macOS can use only `host`. The default profile stops on macOS with an error that names `BENCH_PROFILE=host`.

Run one benchmark run at a time, on an idle PC. A second run stops with `another benchmark run holds <lock>. Wait for it to end.`

A run across midnight UTC builds a new seeded test database. That build adds time to the run.

A small profile can slow a run by memory reclaim, with no OOM kill. So a slower number on a small profile is not always a slower code path.

## Run the benchmarks

- `make bench-profiles` shows the profiles and the default.
- `make bench BENCH_OUT=<dir>` runs the benchmarks of the working tree into `<dir>`.
- `make bench-compare` runs the benchmarks on `d507ab8` and on the working tree. It needs the snapshot that `make bench-harness` saved on this PC.
- `make bench-report` writes `docs/BENCHMARKS.md` from the data of one profile. When the profile has no data, it stops and names the command to run.

These variables change a run:

| Variable | Meaning | Default |
|---|---|---|
| `BENCH_PROFILE` | The profile. | `vps-2c4g` |
| `BENCH_RUNS` | The runs of each benchmark binary. | 10 |
| `BENCH_SUITE_RUNS` | The runs of the test suite. Use an odd number. | 3 |

Each run writes its raw data to `docs/benchmarks/<profile>/`. Git ignores that folder. `docs/BENCHMARKS.md` is the tracked report.

One profile takes about 50 minutes with the defaults. A small profile takes longer.

This example runs and reports one profile:

```sh
make bench-compare BENCH_PROFILE=vps-1c1g
make bench-report BENCH_PROFILE=vps-1c1g
```

## Read the report

The machine table has the rows `Profile`, `Core limit`, and `Memory limit`. Data from before the profiles shows `not recorded`.

A paragraph after the machine table tells the reader that the numbers come from one PC, not from a VPS. For `host`, it says that the PC had no limit.

On a `vps-*` profile, the two test suite rows have the suffix `(no limit)`.

A stop by the memory limit is a result, not a failed run. On `host`, a failure stops the run.

The report uses these marks:

| Mark | Meaning |
|---|---|
| `(stopped by the memory limit)` | The OOM killer stopped the startup test or the soak. The cell shows `— (stopped by the memory limit)`. The Change and Result cells show `—`. |
| `(over the 100 ms limit)` | A startup value of a `vps-*` profile is more than 100 ms. |
| `(a helper was stopped by the memory limit)` | The OOM killer stopped a process of the soak, but the gateway gave its max RSS. |
| `(over the 40 MB limit)` | The soak failed, and the max RSS is more than 40960 KiB. |
| `(the soak failed)` | The soak failed for another cause. |

The list of stopped runs follows the hot-path table. Each line has this form: `Stopped by the memory limit: <pkg> on the <side> side, runs <n>, <m>.` A benchmark that stopped on both sides has no row in the hot-path table. So this list is its only record.
