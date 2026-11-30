
The worker pool delivers it, not the code that handles your request.

Step 1: you create the event (handler)

POST /api/v1/events goes to createEvent in handler.go, which calls store.CreateEvent. That function:
- saves the event,
- adds one delivery for each enabled webhook, with status = "pending",
- answers 202 Accepted right away.

The handler doesn't send anything. It only writes down "this needs to be delivered".

Step 2: a worker picks it up (worker/pool.go)

Since the program started, pool.Run(ctx) has been running 3 workers in the background. Each worker repeats this in loop:

every 500ms:
ClaimDue()   → "is there a pending delivery that is due?"
yes → mark it "processing", take it
no  → wait 500ms, check again

Step 3: the worker sends it

send() does an HTTP POST of the payload to the webhook URL, for example http://localhost:9000/ok.

Step 4: the worker saves the result

SaveResult() sets the delivery to success for a 2xx answer, and to failed for anything else.

The whole flow

You ──POST /events──► Handler ──► Store: event + deliveries (pending)
│
└──► 202 Accepted (you're done, fast)

           (in the background, all the time)
Worker ──ClaimDue──► Store: pending → processing
│
└──send POST──► Receiver (:9000)
│
└──SaveResult──► Store: success / failed

Why split it like this?

- A fast answer: the client doesn't wait for slow receivers. Even if a receiver takes 10 seconds, POST /events still answers immediately.
- Retries: a worker can try again later without the client waiting, which is the next step.
- Many webhooks: one event for 50 webhooks still answers right away, and the workers share the sending.

Which worker gets the delivery?

Nobody assigns it. Whichever worker asks first gets it.

Run starts 3 goroutines, and each one runs the same loop function on its own:
for i := 1; i <= p.workers; i++ {
wg.Go(func() { p.loop(ctx, i) }) // worker 1, 2, 3
}

All 3 keep calling ClaimDue(). Inside ClaimDue, the mutex lets only one worker in at a time:
s.mu.Lock()          // worker 2 gets in first; 1 and 3 wait here
defer s.mu.Unlock()
// find a pending delivery → set it to "processing" → return it

So:
1. Worker 2 gets the lock, finds delivery A (pending), sets it to processing and takes it.
2. It unlocks. Worker 1 gets in, but A is now processing, so it skips A and takes delivery B, or finds nothing.
3. Worker 3 gets in and finds nothing, so it goes back to waiting.

Because "find" and "mark processing" happen together under one lock, two workers can never take the same delivery. Which worker wins is random. That's why your logs showed worker=3 for one delivery and worker=1 for the other.

How does the 500ms wait work?

ticker := time.NewTicker(500 * time.Millisecond)
A ticker is a clock that puts a value into the channel ticker.C every 500ms.

for {
// A. Take jobs until none are left.
for ctx.Err() == nil {
job, ok := p.store.ClaimDue(time.Now().UTC())
if !ok {
break        // nothing to do → go to B
}
p.process(...)   // send it, then loop and ask again right away
}

        // B. Sleep until one of these happens.
        select {
        case <-ctx.Done():   // Ctrl+C → stop the worker
                return
        case <-ticker.C:     // 500ms passed → go back to A
        }
}

- Part A: while there is work, the worker does not wait. It takes job after job right away.
- Part B: when there's nothing left, select blocks, meaning the goroutine sleeps and uses no CPU. It wakes up when the ticker fires (500ms later) or when you press Ctrl+C, whichever comes first.

Example timeline

0ms     all 3 workers: ClaimDue → nothing → sleep in select
200ms   you POST an event → 2 pending deliveries
500ms   tick! all 3 wake up
worker 3 → gets delivery A → sends
worker 1 → gets delivery B → sends
worker 2 → nothing → sleeps
~510ms  worker 3 done → ClaimDue → nothing → sleeps
worker 1 done → ClaimDue → nothing → sleeps
1000ms  tick! all check again → nothing → sleep
...

So a new delivery waits at most about 500ms before a worker picks it up. Each worker has its own ticker, so their wake-ups aren't perfectly in sync, but that doesn't matter: the mutex keeps them safe either way.





I wrote internal/worker/signature_test.go. All 5 tests pass, and go vet passes.

┌─────────────────────────────────┬────────────────────────────────────────────────────────────────────────────────────────────────────────────────────────────────────────┐
│              Test               │                                                             What it checks                                                             │
├─────────────────────────────────┼────────────────────────────────────────────────────────────────────────────────────────────────────────────────────────────────────────┤
│ matches known value             │ Sign gives the same result as openssl, which I ran separately. This proves the format is exactly HMAC(secret, timestamp + "." + body). │
├─────────────────────────────────┼────────────────────────────────────────────────────────────────────────────────────────────────────────────────────────────────────────┤
│ same input gives same signature │ It's predictable, so the receiver can rebuild it.                                                                                      │
├─────────────────────────────────┼────────────────────────────────────────────────────────────────────────────────────────────────────────────────────────────────────────┤
│ different secret                │ Someone without the secret can't make a valid signature.                                                                               │
├─────────────────────────────────┼────────────────────────────────────────────────────────────────────────────────────────────────────────────────────────────────────────┤
│ different timestamp             │ An old request can't be reused with a new time.                                                                                        │
├─────────────────────────────────┼────────────────────────────────────────────────────────────────────────────────────────────────────────────────────────────────────────┤
│ different body                  │ Changing the body breaks the signature.                                                                                                │
└─────────────────────────────────┴────────────────────────────────────────────────────────────────────────────────────────────────────────────────────────────────────────┘

The known-value test matters most. The other tests would still pass if Sign used the wrong format, for example if it left out the ".". A receiver written in Python or Node would then get a different signature and reject every request. Comparing against openssl catches that.

To run it:
go test ./internal/worker -run TestSign -v





2. Stuck deliveries

The normal flow of one delivery:
pending  →  ClaimDue sets "processing"  →  send  →  SaveResult sets success / failed / pending

What a crash does: suppose the app crashes (power cut, Task Manager kill, a panic) after ClaimDue but before SaveResult.
- The row stays at status = 'processing' in the database.
- ClaimDue only picks status = 'pending', so no worker will ever take it again.
- That delivery is stuck forever: never sent, never failed, never retried.

The memory store never had this problem because a crash wiped all the data anyway. Postgres keeps everything, including the half-finished state.

Why Ctrl+C isn't a problem: graceful shutdown waits for the current job to finish (context.WithoutCancel), so the result is always saved. Only a hard crash leaves rows stuck.

The fix: run one SQL statement at startup in main.go, before the workers start:
UPDATE deliveries SET status = 'pending', next_attempt_at = NOW()
WHERE status = 'processing'
- When the app starts, no worker is running yet, so any row in processing must be left over from a crash.
- Setting it back to pending makes the workers pick it up and send it again.

The side effect: a possible duplicate. Maybe the crash came after the receiver got the webhook but before we saved the result. Then the receiver gets it twice. That's acceptable: it's called at-least-once delivery, and almost every webhook system works this way, including Stripe and GitHub. That's why each request carries the X-HookFlow-Delivery header: the receiver can see it has already handled that delivery ID and ignore the duplicate.


Every integration test empties all tables first. So they refuse to run unless the database name contains "test", which protects your real hookflow data.

To run them, create a separate test database once, load the schema, and point the tests at it:
psql -U hookflow -d postgres -c "CREATE DATABASE hookflow_test OWNER hookflow"
psql -U hookflow -d hookflow_test -f migrations/001_init.sql
$env:TEST_DATABASE_URL = "postgres://hookflow:hookflow@localhost:5432/hookflow_test?sslmode=disable"
go test ./internal/store -v