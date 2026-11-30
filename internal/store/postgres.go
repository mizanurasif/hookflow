package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"hookflow/internal/models"
	"time"
)

// PostgresStore keeps data in PostgreSQL. All SQL lives in this file.
type PostgresStore struct {
	db *sql.DB
}

func NewPostgresStore(db *sql.DB) *PostgresStore {
	return &PostgresStore{db: db}
}

// Ping sends a tiny request to the database to check it is reachable.
func (s *PostgresStore) Ping(ctx context.Context) error {
	return s.db.PingContext(ctx)
}

/*---------------WebHook--------------------*/

// The columns we read for a webhook, in the order scanWebhook expects.
const webhookColumns = `id, name, url, secret, enabled, created_at`
const eventhookColumns = `id, event_type, payload, created_at`
const deliverieshookColumns = `id, event_id, webhook_id, status, attempts, max_attempts, next_attempt_at, last_status_code, last_error, created_at, updated_at`
const deliveryattempshookColumns = `id, delivery_id, attempt_number, status_code, response_body, error, duration_ms, attempted_at`

// scanner is anything with a Scan method: *sql.Row (one row) or *sql.Rows (many rows).
type scanner interface {
	Scan(dest ...any) error
}

// scanWebhook copies one row into a Webhook.
func scanWebhook(row scanner) (models.Webhook, error) {
	var w models.Webhook
	err := row.Scan(&w.ID, &w.Name, &w.URL, &w.Secret, &w.Enabled, &w.CreatedAt)
	return w, err
}
func scanEvent(row scanner) (models.Event, error) {
	var e models.Event
	err := row.Scan(&e.ID, &e.EventType, &e.Payload, &e.CreatedAt)
	return e, err
}
func scanDelivery(row scanner) (models.Delivery, error) {
	var d models.Delivery
	err := row.Scan(&d.ID, &d.EventID, &d.WebhookID, &d.Status, &d.Attempts, &d.MaxAttempts, &d.NextAttemptAt, &d.LastStatusCode, &d.LastError, &d.CreatedAt, &d.UpdatedAt)
	return d, err
}

// scanAttempt copies one row into a DeliveryAttempt.
func scanAttempt(row scanner) (models.DeliveryAttempt, error) {
	var a models.DeliveryAttempt
	err := row.Scan(&a.ID, &a.DeliveryID, &a.AttemptNumber, &a.StatusCode, &a.ResponseBody, &a.Error, &a.DurationMs, &a.AttemptedAt)
	return a, err
}

func (s *PostgresStore) CreateWebhook(ctx context.Context, name, url, secret string) (models.Webhook, error) {
	// $1, $2... are placeholders. Values are sent separately, so SQL injection is impossible.
	// RETURNING gives back the row the database saved (created_at is set by DEFAULT NOW()).
	row := s.db.QueryRowContext(ctx, `
		INSERT INTO webhooks (id, name, url, secret, enabled)
		VALUES ($1, $2, $3, $4, TRUE)
		RETURNING `+webhookColumns,
		newID(), name, url, secret)
	return scanWebhook(row)
}

func (s *PostgresStore) ListWebhooks(ctx context.Context) ([]models.Webhook, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+webhookColumns+` FROM webhooks ORDER BY created_at`)
	if err != nil {
		return nil, err
	}
	defer rows.Close() // always close, or the connection is never given back to the pool

	webhooks := []models.Webhook{} // empty, not nil, so JSON shows [] instead of null
	for rows.Next() {
		w, err := scanWebhook(rows)
		if err != nil {
			return nil, err
		}
		webhooks = append(webhooks, w)
	}
	return webhooks, rows.Err() // an error that happened while reading the rows
}

func (s *PostgresStore) GetWebhook(ctx context.Context, id string) (models.Webhook, error) {
	row := s.db.QueryRowContext(ctx, `SELECT `+webhookColumns+` FROM webhooks WHERE id = $1`, id)
	w, err := scanWebhook(row)
	if errors.Is(err, sql.ErrNoRows) {
		return models.Webhook{}, ErrNotFound // no row = unknown id → 404
	}
	return w, err
}

// SetWebhookEnabled turns a webhook on or off.
// A disabled webhook gets no new deliveries (see CreateEvent).
func (s *PostgresStore) SetWebhookEnabled(ctx context.Context, id string, enabled bool) (models.Webhook, error) {
	row := s.db.QueryRowContext(ctx, `
		UPDATE webhooks SET enabled = $2, updated_at = NOW()
		WHERE id = $1
		RETURNING `+webhookColumns,
		id, enabled)
	w, err := scanWebhook(row)
	if errors.Is(err, sql.ErrNoRows) {
		return models.Webhook{}, ErrNotFound // nothing was updated
	}
	return w, err
}

// DeleteWebhook removes the webhook. ON DELETE CASCADE in the schema
// removes its deliveries and their attempts too.
func (s *PostgresStore) DeleteWebhook(ctx context.Context, id string) error {
	res, err := s.db.ExecContext(ctx, `DELETE FROM webhooks WHERE id = $1`, id)
	if err != nil {
		return err
	}
	n, err := res.RowsAffected() // how many rows were deleted
	if err != nil {
		return err
	}
	if n == 0 {
		return ErrNotFound
	}
	return nil
}

// ---------- events ----------
func (s *PostgresStore) CreateEvent(ctx context.Context, eventType string, payload json.RawMessage) (models.Event, int, error) {
	// 1. Start the transaction with optional isolation levels
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelReadCommitted})
	if err != nil {
		return models.Event{}, 0, err
	}
	// 2. Defer rollback; this is a safe no-op if tx.Commit() succeeds first
	defer tx.Rollback()

	// 3. Execute queries using `tx` (never `db`, which runs outside the transaction)
	row := tx.QueryRowContext(ctx, `
		INSERT INTO events (id, event_type, payload)
		VALUES ($1, $2, $3)
		RETURNING `+eventhookColumns,
		newID(), eventType, payload)
	e, err := scanEvent(row)
	if err != nil {
		return models.Event{}, 0, err
	}

	// One pending delivery per enabled webhook, in a single statement.
	// SELECT reads the webhooks inside the same transaction, so no loop is needed.
	// status, attempts, max_attempts and next_attempt_at come from the column DEFAULTs.
	res, err := tx.ExecContext(ctx, `
		INSERT INTO deliveries (id, event_id, webhook_id)
		SELECT gen_random_uuid(), $1, id FROM webhooks WHERE enabled`,
		e.ID)
	if err != nil {
		return models.Event{}, 0, err
	}
	created, err := res.RowsAffected() // how many deliveries were inserted
	if err != nil {
		return models.Event{}, 0, err
	}

	// 4. Commit the transaction
	if err := tx.Commit(); err != nil {
		return models.Event{}, 0, err
	}
	return e, int(created), nil
}

func (s *PostgresStore) ListEvents(ctx context.Context) ([]models.Event, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+eventhookColumns+` FROM events ORDER BY created_at`)
	if err != nil {
		return nil, err
	}
	defer rows.Close() // always close, or the connection is never given back to the pool

	events := []models.Event{} // empty, not nil, so JSON shows [] instead of null
	for rows.Next() {
		e, err := scanEvent(rows)
		if err != nil {
			return nil, err
		}
		events = append(events, e)
	}
	return events, rows.Err()
}

func (s *PostgresStore) GetEvent(ctx context.Context, id string) (models.Event, error) {
	row := s.db.QueryRowContext(ctx, `SELECT `+eventhookColumns+` FROM events WHERE id = $1`, id)
	e, err := scanEvent(row)
	if errors.Is(err, sql.ErrNoRows) {
		return models.Event{}, ErrNotFound
	}
	return e, err
}

// ---------- deliveries ----------
func (s *PostgresStore) ListDeliveriesForEvent(ctx context.Context, eventID string) ([]models.Delivery, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+deliverieshookColumns+` FROM deliveries WHERE event_id = $1 ORDER BY created_at`, eventID)
	if err != nil {
		return nil, err
	}
	defer rows.Close() // always close, or the connection is never given back to the pool

	deliveries := []models.Delivery{} // empty, not nil, so JSON shows [] instead of null
	for rows.Next() {
		d, err := scanDelivery(rows)
		if err != nil {
			return nil, err
		}
		deliveries = append(deliveries, d)
	}
	return deliveries, rows.Err()
}

func (s *PostgresStore) GetDelivery(ctx context.Context, deliveryID string) (models.Delivery, error) {
	row := s.db.QueryRowContext(ctx, `SELECT `+deliverieshookColumns+` FROM deliveries WHERE id = $1`, deliveryID)
	d, err := scanDelivery(row)
	if errors.Is(err, sql.ErrNoRows) {
		return models.Delivery{}, ErrNotFound // no row = unknown id → 404
	}
	return d, err
}

// GetDeliveryAttempt returns every attempt of one delivery, oldest first.
func (s *PostgresStore) GetDeliveryAttempt(ctx context.Context, deliveryID string) ([]models.DeliveryAttempt, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT `+deliveryattempshookColumns+` FROM delivery_attempts
		WHERE delivery_id = $1
		ORDER BY attempt_number`,
		deliveryID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	attempts := []models.DeliveryAttempt{} // empty, not nil, so JSON shows [] instead of null
	for rows.Next() {
		a, err := scanAttempt(rows)
		if err != nil {
			return nil, err
		}
		attempts = append(attempts, a)
	}
	return attempts, rows.Err()
}

// RetryDelivery puts a failed delivery back in the queue with one more attempt allowed.
func (s *PostgresStore) RetryDelivery(ctx context.Context, id string) (models.Delivery, error) {
	// WHERE status = 'failed' makes the check and the update one step,
	// so two retry requests at the same time can't both succeed.
	row := s.db.QueryRowContext(ctx, `
		UPDATE deliveries
		SET status = 'pending', max_attempts = attempts + 1,
		    next_attempt_at = NOW(), updated_at = NOW()
		WHERE id = $1 AND status = 'failed'
		RETURNING `+deliverieshookColumns,
		id)
	d, err := scanDelivery(row)
	if !errors.Is(err, sql.ErrNoRows) {
		return d, err // updated (err is nil), or a real database error
	}

	// Nothing was updated: either the id is unknown (404) or it is not failed (409).
	if _, err := s.GetDelivery(ctx, id); err != nil {
		return models.Delivery{}, err // ErrNotFound or a database error
	}
	return models.Delivery{}, ErrNotFailed
}

// ---------- used by the worker ----------

// ClaimDue picks the oldest due pending delivery, marks it processing,
// adds 1 to attempts, and returns everything the worker needs to send it.
// It is ONE statement, so the pick and the update can't be split by another worker.
// Returns false (and no error) when nothing is due.
func (s *PostgresStore) ClaimDue(ctx context.Context, now time.Time) (models.DeliveryJob, bool, error) {
	// next: find one due delivery and lock it.
	//   FOR UPDATE   = lock the row until this statement ends.
	//   SKIP LOCKED  = if another worker already locked a row, skip it instead of waiting,
	//                  so two workers never get the same delivery.
	// UPDATE ... FROM: change that delivery and join its event and webhook,
	//   so RETURNING gives the payload, URL and secret in the same step.
	row := s.db.QueryRowContext(ctx, `
		WITH next AS (
			SELECT id FROM deliveries
			WHERE status = 'pending' AND next_attempt_at <= $1
			ORDER BY next_attempt_at
			LIMIT 1
			FOR UPDATE SKIP LOCKED
		)
		UPDATE deliveries d
		SET status = 'processing', attempts = d.attempts + 1, updated_at = NOW()
		FROM next, events e, webhooks w
		WHERE d.id = next.id AND e.id = d.event_id AND w.id = d.webhook_id
		RETURNING d.id, d.event_id, d.webhook_id, d.attempts, d.max_attempts,
		          e.event_type, e.payload, w.url, w.secret`,
		now)

	var j models.DeliveryJob
	err := row.Scan(&j.DeliveryID, &j.EventID, &j.WebhookID, &j.Attempt, &j.MaxAttempts,
		&j.EventType, &j.Payload, &j.URL, &j.Secret)
	if errors.Is(err, sql.ErrNoRows) {
		return models.DeliveryJob{}, false, nil // nothing is due: not an error
	}
	if err != nil {
		return models.DeliveryJob{}, false, err
	}
	return j, true, nil
}

// ResetStuck puts every "processing" delivery back to "pending", due now.
//
// Why: a worker marks a delivery "processing" when it claims it. If the app
// crashes before SaveResult, nobody will ever finish it, and ClaimDue only
// picks "pending" rows, so it would stay stuck forever.
//
// attempts - 1: ClaimDue already counted the attempt, but it was never saved in
// delivery_attempts, so we give it back. The receiver may still have got the
// request; sending it again is fine because delivery is at-least-once.
//
// Only safe at startup, before the workers run: then no row is really being processed.
func (s *PostgresStore) ResetStuck(ctx context.Context) (int64, error) {
	res, err := s.db.ExecContext(ctx, `
		UPDATE deliveries
		SET status = 'pending',
		    attempts = GREATEST(attempts - 1, 0),
		    next_attempt_at = NOW(),
		    updated_at = NOW()
		WHERE status = 'processing'`)
	if err != nil {
		return 0, err
	}
	return res.RowsAffected() // how many rows the UPDATE changed
}

// claimDueOld is the first version (4 queries in a transaction), kept for learning.
// It works, but ClaimDue above does the same in one statement. Not used.
func (s *PostgresStore) claimDueOld(ctx context.Context, now time.Time) (models.DeliveryJob, bool, error) {
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelReadCommitted})
	if err != nil {
		return models.DeliveryJob{}, false, err
	}
	defer tx.Rollback()
	// FOR UPDATE SKIP LOCKED: lock this row so another worker skips it (no duplicate sends).
	// <= $2 uses the now parameter; ORDER BY + LIMIT 1 takes the oldest due delivery.
	rowDelivery := tx.QueryRowContext(ctx, `
		SELECT `+deliverieshookColumns+` FROM deliveries
		WHERE status = $1 AND next_attempt_at <= $2
		ORDER BY next_attempt_at
		LIMIT 1
		FOR UPDATE SKIP LOCKED`,
		models.StatusPending, now)
	delivery, err := scanDelivery(rowDelivery)
	if errors.Is(err, sql.ErrNoRows) {
		return models.DeliveryJob{}, false, nil // nothing is due: not an error
	}
	if err != nil {
		return models.DeliveryJob{}, false, err
	}
	rowEvent := tx.QueryRowContext(ctx, `SELECT `+eventhookColumns+` FROM events WHERE id = $1`, delivery.EventID)
	event, err := scanEvent(rowEvent)
	if err != nil {
		return models.DeliveryJob{}, false, err
	}
	rowWebhook := tx.QueryRowContext(ctx, `SELECT `+webhookColumns+` FROM webhooks Where id = $1`, delivery.WebhookID)
	webhook, err := scanWebhook(rowWebhook)
	if err != nil {
		return models.DeliveryJob{}, false, err
	}
	rowUpdatedDelivery := tx.QueryRowContext(ctx, `
		UPDATE deliveries
		SET status = 'processing', attempts = attempts + 1, updated_at = NOW()
		WHERE id = $1
		RETURNING `+deliverieshookColumns,
		delivery.ID)

	delivery, err = scanDelivery(rowUpdatedDelivery)
	if err != nil {
		return models.DeliveryJob{}, false, err
	}

	if err := tx.Commit(); err != nil {
		return models.DeliveryJob{}, false, err
	}
	return models.DeliveryJob{
		DeliveryID:  delivery.ID,
		EventID:     event.ID,
		WebhookID:   webhook.ID,
		Attempt:     delivery.Attempts,
		MaxAttempts: delivery.MaxAttempts,
		EventType:   event.EventType,
		Payload:     event.Payload,
		URL:         webhook.URL,
		Secret:      webhook.Secret,
	}, true, nil
}

// SaveResult records one attempt and updates the delivery, in one transaction,
// so we never have an attempt row without the delivery change (or the opposite).
// A nil pointer (statusCode, responseBody, errMsg) is saved as NULL.
func (s *PostgresStore) SaveResult(ctx context.Context, deliveryID string, status string, statusCode *int, nextAttemptAt time.Time, responseBody *string, errMsg *string, durationMs int64) error {
	tx, err := s.db.BeginTx(ctx, nil) // nil = default options (READ COMMITTED)
	if err != nil {
		return err
	}
	defer tx.Rollback() // no-op after a successful Commit

	// 1. Update the delivery.
	//    next_attempt_at only changes when the delivery goes back to pending (a retry);
	//    for success/failed, Decide returns a zero time, so we keep the old value.
	//    RETURNING attempts gives the attempt number (ClaimDue already added 1).
	var attemptNumber int
	err = tx.QueryRowContext(ctx, `
		UPDATE deliveries
		SET status = $2,
		    next_attempt_at = CASE WHEN $2 = 'pending' THEN $3 ELSE next_attempt_at END,
		    last_status_code = $4,
		    last_error = $5,
		    updated_at = NOW()
		WHERE id = $1
		RETURNING attempts`,
		deliveryID, status, nextAttemptAt, statusCode, errMsg).Scan(&attemptNumber)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrNotFound // the delivery was deleted (e.g. its webhook was removed)
	}
	if err != nil {
		return err
	}

	// 2. Add the attempt to the history.
	if _, err := tx.ExecContext(ctx, `
		INSERT INTO delivery_attempts
		    (id, delivery_id, attempt_number, status_code, response_body, error, duration_ms)
		VALUES ($1, $2, $3, $4, $5, $6, $7)`,
		newID(), deliveryID, attemptNumber, statusCode, responseBody, errMsg, durationMs); err != nil {
		return err
	}

	// 3. Save both changes together.
	return tx.Commit()
}
