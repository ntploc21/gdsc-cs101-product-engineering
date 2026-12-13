package flags

import (
	"log"
	"sync"
	"sync/atomic"
	"time"
)

// ---------------------------------------------------------------------------
// EVALUATION LOG BATCHER
//
// Every flag evaluation is recorded for the dashboard's analytics. Doing that as
// one INSERT per request means one database commit per request -- and with a
// single SQLite connection those commits queue up behind each other (and behind
// the user's real work, like incrementing a counter).
//
// The batcher instead buffers evaluations in memory and writes them in ONE
// transaction every ~200ms (or sooner if a batch fills up). The request path
// becomes a cheap in-memory append, and the commit cost is paid once per batch.
//
// Trade-offs, all deliberate:
//   - Analytics are eventually consistent: a row shows up within FlushEvery.
//   - The log is best-effort (as it already was): if the buffer is full the row
//     is DROPPED and counted, so logging can never slow down or fail a request.
//   - A hard crash can lose the unflushed tail. A graceful shutdown calls Close,
//     which flushes.
// ---------------------------------------------------------------------------

// BatcherOptions tunes an EvalBatcher. Zero values pick sensible defaults.
type BatcherOptions struct {
	FlushEvery time.Duration // max time a row waits in memory (default 200ms)
	MaxBatch   int           // flush early once this many rows are buffered (default 200)
	MaxBuffer  int           // hard cap on buffered rows; beyond it rows are dropped (default 10000)
}

func (o BatcherOptions) withDefaults() BatcherOptions {
	if o.FlushEvery <= 0 {
		o.FlushEvery = 200 * time.Millisecond
	}
	if o.MaxBatch <= 0 {
		o.MaxBatch = 200
	}
	if o.MaxBuffer <= 0 {
		o.MaxBuffer = 10000
	}
	return o
}

// pendingEval is an evaluation plus the moment it happened. We timestamp when it
// is ENQUEUED, not when the batch is written, so analytics show the real time.
type pendingEval struct {
	e  Evaluation
	at time.Time
}

// EvalBatcher buffers evaluations and writes them to the store in batches.
// It is safe for concurrent use.
type EvalBatcher struct {
	store *Store
	opt   BatcherOptions

	mu     sync.Mutex // guards buf and closed
	buf    []pendingEval
	closed bool

	flushMu sync.Mutex // serialises writes so Flush() waits for any in-flight flush
	dropped atomic.Int64

	kick      chan struct{} // "a batch is full" nudge to the background loop
	stop      chan struct{}
	done      chan struct{}
	closeOnce sync.Once
}

// NewEvalBatcher starts a batcher and its background flush loop. Call Close when
// done (it flushes whatever is still buffered).
func NewEvalBatcher(store *Store, opt BatcherOptions) *EvalBatcher {
	b := &EvalBatcher{
		store: store,
		opt:   opt.withDefaults(),
		kick:  make(chan struct{}, 1),
		stop:  make(chan struct{}),
		done:  make(chan struct{}),
	}
	go b.loop()
	return b
}

// Log queues an evaluation. It never blocks on the database and never fails; if
// the buffer is full (or the batcher is closed) the row is dropped and counted.
func (b *EvalBatcher) Log(e Evaluation) {
	b.mu.Lock()
	if b.closed || len(b.buf) >= b.opt.MaxBuffer {
		b.mu.Unlock()
		b.dropped.Add(1)
		return
	}
	b.buf = append(b.buf, pendingEval{e: e, at: time.Now().UTC()})
	full := len(b.buf) >= b.opt.MaxBatch
	b.mu.Unlock()

	if full {
		select {
		case b.kick <- struct{}{}:
		default: // a flush is already requested
		}
	}
}

// Flush synchronously writes everything logged before the call. When it returns,
// those rows are in the database. (Tests, and anything that must read its own
// writes, use this.)
func (b *EvalBatcher) Flush() {
	b.flushMu.Lock()
	defer b.flushMu.Unlock()

	b.mu.Lock()
	batch := b.buf
	b.buf = nil
	b.mu.Unlock()

	if len(batch) == 0 {
		return
	}
	if err := b.store.logEvaluations(batch); err != nil {
		// Best-effort log: don't retry forever or grow without bound.
		b.dropped.Add(int64(len(batch)))
		log.Printf("flags: dropping %d evaluation log rows: %v", len(batch), err)
	}
}

// Dropped reports how many evaluations were discarded (buffer full, closed, or
// a failed write). A healthy system keeps this at 0.
func (b *EvalBatcher) Dropped() int64 { return b.dropped.Load() }

// Close stops the background loop and flushes the remaining rows. Idempotent.
func (b *EvalBatcher) Close() {
	b.closeOnce.Do(func() {
		b.mu.Lock()
		b.closed = true
		b.mu.Unlock()
		close(b.stop)
		<-b.done
		b.Flush()
	})
}

func (b *EvalBatcher) loop() {
	defer close(b.done)
	t := time.NewTicker(b.opt.FlushEvery)
	defer t.Stop()
	for {
		select {
		case <-t.C:
			b.Flush()
		case <-b.kick:
			b.Flush()
		case <-b.stop:
			return
		}
	}
}

// logEvaluations inserts a whole batch in a single transaction (one commit).
func (s *Store) logEvaluations(batch []pendingEval) error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	stmt, err := tx.Prepare(
		`INSERT INTO flag_evaluations (flag_key, user_id, variant, evaluated_at)
		 VALUES (?, ?, ?, ?)`)
	if err != nil {
		tx.Rollback()
		return err
	}
	defer stmt.Close()
	for _, p := range batch {
		if _, err := stmt.Exec(p.e.FlagKey, p.e.UserID, p.e.Variant,
			p.at.Format(time.RFC3339)); err != nil {
			tx.Rollback()
			return err
		}
	}
	return tx.Commit()
}
