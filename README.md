# FareWeave

FareWeave is a small HTTP service for a synthetic bus network. It keeps raw vehicle taps, assigns them to scheduled runs, reconstructs paid and free-transfer legs, and posts cents owed to carriers. The checked-in service and its tests use synthetic data.

## Run

Go 1.23 or later is required. No third-party Go modules or external services are needed.

```sh
go build ./...
go test -count=1 ./...
go run ./cmd/fareweave -ledger var/demo.json -first-cycle 2026-01
```

With a fresh ledger, replay the example from another terminal using Python 3.

```sh
python3 samples/replay.py http://127.0.0.1:8080
```

The replay modifies and closes cycles in that ledger. Use a new path for each repetition. Restarting the server with the same path and first cycle restores its records.

## Operating desk

| Request | Effect |
| --- | --- |
| `GET /health` | Check service readiness. |
| `GET /catalog` | Read the alias history and current runs. |
| `PUT /catalog/aliases` | Publish a reader code → station mapping effective from a timestamp. Equal code and start replace that mapping. |
| `PUT /catalog/runs` | Publish or correct a run by ID. Run records carry a vehicle, route, carrier, inclusive time range and ordered stops. Loop routes may list the same physical station more than once; each list entry is one actual stop occurrence and its index is the stop order used for distance. |
| `POST /taps` | Record one raw tap. New evidence returns 201, identical replay 200, and a competing payload with the same ID 409. A tap may carry `stop_order`, the voucher's 1-based ordinal of the actual stop within the run. |
| `GET /taps/{id}` | Read a raw tap together with current assignment or its issue. |
| `GET /journeys/{card}` | Reconstruct the card's journeys and list unresolved evidence. |
| `GET /cycles` | Read the next monthly cycle, closed months and ledger revision. |
| `GET /cycles/{cycle}/preview` | Calculate the next open month's changes without saving them. |
| `POST /cycles/{cycle}/close` | Post that month and store its receipt. Repeating a completed close returns its original receipt. |
| `GET /cycles/{cycle}` | Retrieve the immutable closed receipt. |
| `GET /cycles/{cycle}/reconciliation` | Compare frozen line items with cycle totals and read opening and closing balances. |

Requests use JSON. `samples/month-end.json` contains the exact method, path and payload for each step. Timestamps use RFC 3339. Money uses integer cents. Resolution follows the reader alias effective at the tap instant. Run start determines the operating date, using UTC+08:00 and a 04:00 cutoff. Unknown runs and bad assignments remain visible for future correction. Run corrections replace the current published version and replay raw taps while closed receipts stay fixed.

A positive boarding opens a new journey. A zero-paid boarding joins the current journey within 90 minutes of its first boarding when the previous leg has ended at the same station. Alights must be later than the corresponding boarding and farther along its run. For simultaneous records, alights sort before boards, then IDs sort lexically within each kind. A missing alight gives the leg one provisional station interval of weight. Aggregated carrier weights divide the first payment, with remaining cents going to the largest fractional remainders and carrier ID breaking ties.

Loop lines revisit the same physical station on one run. The station string resolved from the reader code stays the transfer identity, while the 0-based index in the run's ordered stops identifies the actual stop occurrence; a leg's weight is the difference between the boarding and alighting occurrence indices, so a ride from the first `central` to the second `central` counts the intervening stop intervals. Each tap's optional `stop_order` (1-based) is distinguishable evidence for which visit it is: assignment uses that occurrence when the station at the given order matches the reader-resolved station, and echoes `stop_order` and `position`. When the voucher's order points at a different station code, the assignment keeps the raw tap and returns issue `stop_order_mismatch` (pending verification), with the candidate occurrences. When a repeated station has no order evidence and the occurrence cannot be pinned down, the assignment returns issue `ambiguous_stop` with `candidates` and no position; the original record is retained and listed as unresolved, while adjacent determinable legs — and the unresolved leg's provisional one-interval weight — still participate in journey reconstruction and month preview. Reader spellings such as `stop_seq` (1-based) and `stop_index`/`stop_position` (0-based) are accepted as aliases for `stop_order`. The loop scenario in `samples/loop-line.json` runs with a server started with `-first-cycle 2026-03`: `python3 samples/replay.py http://127.0.0.1:8080 samples/loop-line.json`.

During a month preview, eligible events come from that or an earlier operating month. The service subtracts cumulative frozen postings from the current target for each journey and carrier. A later month can carry positive and negative changes for an old journey, including a reversal when corrected evidence invalidates the original posting. The sample initially posts January's 500 cents entirely to Alder. The late alight lets Birch's February leg join that journey. February posts Alder −167 and Birch +167, producing cumulative balances of Alder 333 and Birch 167. March has no repeated adjustment.

The on-disk file is owned by one server process. In that process requests read consistent snapshots and writes are serialized, then replace the ledger with a complete file. Keep the local files on the same filesystem and use the default loopback bind for the example. The built-in health endpoint and HTTP tests need no network beyond the optional replay against localhost.
