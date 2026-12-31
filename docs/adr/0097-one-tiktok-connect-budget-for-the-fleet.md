# ADR-0097: One TikTok connect budget for the fleet

**Date**: 2027-01-01
**Status**: Accepted
**Deciders**: caesarakalaeii

## Context

Under `pure-node` signing (ADR-0052) every tiktok-listener pod dials its WebSockets on the
one session the signer keeps warm. The connect budget exists to keep that session's connect
rate below what TikTok scores against it, and it was one token bucket per pod, each sized as
the session's rate divided by the replica count.

Connects do not land evenly on pods. Rooms go live in bursts, TikTok closes sockets under
live rooms, and a pod whose egress TikTok blocks takes on no new rooms (the egress hand-off,
ADR-0007). A busy pod then refuses rooms while its neighbours' tokens go unused:

- Replaying the connects of 2026-12-26 to 2026-12-31 through three buckets of 12/hour with a
  burst of 8 left 66 connects waiting more than 10 minutes, the longest 43 minutes. The same
  connects through one bucket of 36/hour with a burst of 24 left none waiting more than 4.
- Minutes after a rollout on 2026-12-31 one pod had 10 rooms queued on its empty bucket while
  the other two held 5 unused tokens.

Each long wait is a streamer whose chat stays empty, and it fires
`TikTokPureNodeConnectBudgetExhausted`.

## Considered options

- Raise the per-pod rate. 18/hour with a burst of 12 per pod also removes the waits in the
  replay, but it lifts what the session can see in one hour from 60 connects to 90, above
  anything prod has run at, and the next uneven week brings the waits back. Rejected.
- Move leases to the pods that have tokens. A lease handover takes a demand poll and couples
  rebalancing to the budget. Rejected.
- One bucket in Redis whose arithmetic runs in a Lua script. Atomic without retries, but it
  is a second implementation of the bucket that the unit tests cannot reach. Rejected.
- One bucket in Redis, arithmetic in the listener, written back with a compare-and-set.
  Chosen.

## Decision

`TIKTOK_CONNECT_BUDGET_SCOPE=fleet` makes the bucket the fleet's. The default stays `pod`,
for a single-pod installation and as the way back.

- The state is one JSON value, `tiktok:listener:connect-budget`: tokens, the time they were
  counted, the throttle deadline, and the queue of refused rooms with the pod that queued
  each. It expires after a day without a connect; a bucket left alone that long is full.
- A pod reads the value, runs the same bucket code it runs on its own bucket
  (`PureNodeSigner.takeConnectSlot`), and stores the result only if the value has not changed
  since the read (`src/sign/connect-budget-store.ts`). If it has, the pod reads again. A
  pod's own updates run one after another, so only other pods can win that race; an update
  gives up after 20 lost rounds.
- `TIKTOK_MAX_WS_CONNECTS_PER_HOUR` and `TIKTOK_WS_CONNECT_BURST` are the session's rate and
  burst under this scope, no longer one pod's share. The three settings change together.
- Refused rooms queue in one order across pods, and a room keeps its place when its lease
  moves to another pod.
- A refused handshake throttles the bucket to 6 connects/hour with no burst for an hour, as
  before. The bucket being shared, that now slows every pod.
- `tiktok_connect_budget_waiting_rooms` and `tiktok_connect_budget_oldest_wait_seconds` stay
  per pod: a pod counts the rooms it queued itself.

## Consequences

- Idle tokens are no longer stranded on one pod. What the session can see in an hour is
  unchanged: burst plus rate.
- A restart no longer refills the bucket. The re-dials of a rollout draw on what the fleet
  has left, where each restarted pod used to start with a full burst.
- The throttle is stricter than it was: before, only the pod that was refused slowed down.
- When Redis answers with an error (a failover, for example), a pod paces on its own copy of
  the bucket and logs a warning. That copy is charged with that pod's connects only, so until
  Redis answers again the fleet can dial at up to replicas x the rate. While the Redis client
  is reconnecting it queues commands, so during an outage a connect waits, like every other
  Redis call in the pod.
- Pods stamp the state with their own clocks. Clock skew between nodes shifts refill by the
  size of the skew, which at a few dozen connects an hour does not matter.
- During a rollout that changes the scope, old pods pace themselves and new pods share; the
  mix lasts as long as the rollout.
