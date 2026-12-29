# Speed and memory

`bench/run.sh` measures the engine on a small server: **1 CPU and 1 GB for OpenFMR**, 2 CPUs and 2 GB for PostgreSQL 18. It always uses the same 200 made-up patients and 2,000 observations, and 8 clients at once. It needs Docker and Go.

**These numbers are for finding out whether a change makes OpenFMR slower or heavier. They are not a comparison with other servers**, and they depend on the machine.

## Results of 2026-12-29

On a laptop with an Intel i5-1038NG7, in Docker Desktop for Mac, which makes networking and saving slower than on a Linux server:

| Request | Per second | Half are faster than | 95% are faster than | Engine CPU for each |
|---|--:|--:|--:|--:|
| read | 374 | 13.1 ms | 56.9 ms | 1.97 ms |
| search: one patient's results by code | 244 | 21.0 ms | 69.5 ms | 3.22 ms |
| search: patients by name | 354 | 14.3 ms | 57.7 ms | 2.21 ms |
| $validate | 541 | 9.8 ms | 46.4 ms | 1.86 ms |
| create | 240 | 20.1 ms | 69.2 ms | 3.08 ms |
| update | 144 | 69.2 ms | 93.6 ms | 3.71 ms |

| Resource | |
|---|--:|
| Time to start | 305 ms |
| Memory at rest | 26 MB |
| Most memory used | 33 MB |
| Container image | 14.5 MB |
| Database space for each Observation | 3232 bytes |

A second run gave the same engine CPU within 6% and the same memory. Times to answer varied more.

## What we learn from it

- **Memory is not a problem.** The most it used was 33 MB of the 1 GB.
- **Most of the time is spent waiting for PostgreSQL**, not in the engine. A save sends about ten messages to the database one after another. Sending fewer is the best way to make it faster.
- **Updates are the slowest.** Each one deletes and writes all search values of the record again, even those that did not change. No single query stands out.

## Limits

On a pull request, CI measures the code before and after on the same machine, and warns when one of these grows by more than:

| | |
|---|--:|
| Engine CPU for each request | 20% |
| Middle answer time | 30% |
| Memory at rest | 15% |
| Most memory used | 25% |
| Time to start | 50% |
| Container image | 10% |
| Database space for each Observation | 10% |

To compare two results yourself: `go run ./bench -compare before.json after.json`
