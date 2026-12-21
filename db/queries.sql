-- Statements are independent examples, NOT one script to execute end to end.
-- $n denotes a bound parameter. Status names are domain constants, not user input.
-- Execute each named statement separately with its own parameters.

-- 1. All documents for one batch, ordered stably. $1: batch_no.
-- name: DocumentsByBatch :many
SELECT d.*, b.batch_no, b.created_at AS batch_created_at,
       p.effective_status AS batch_status, p.total AS total_documents
FROM batches b
JOIN documents d ON d.batch_id = b.id
JOIN batch_progress p ON p.id = b.id
WHERE b.batch_no = $1
ORDER BY d.id;

-- 2. One row per batch; FILTER-based view includes every status with zero counts.
-- No external input, hence no artificial parameter is needed.
-- name: BatchCounts :many
SELECT batch_no, total, pending, processing, success, failed, retryable_failed,
       effective_status AS status, done
FROM batch_progress
ORDER BY id;

-- 3. Unfinished batches, INCLUDING FAILED documents eligible for future retry.
-- A future next_retry_at does not make the batch completed.
-- name: UnfinishedBatches :many
SELECT b.id, b.batch_no, b.created_at, b.updated_at,
       p.effective_status AS status, p.total AS total_documents
FROM batches b JOIN batch_progress p ON p.id = b.id
WHERE EXISTS (
    SELECT 1 FROM documents d
    WHERE d.batch_id = b.id
      AND (d.status IN ('PENDING', 'PROCESSING')
           OR (d.status = 'FAILED' AND d.attempt_count < d.max_attempts))
)
ORDER BY b.id;

-- 4. Retryable failures for $1: batch_no, with backoff already due.
-- <= now(), not = now(): equality would miss almost all scheduled retries.
-- name: RetryableDocuments :many
SELECT d.* FROM documents d JOIN batches b ON b.id = d.batch_id
WHERE b.batch_no = $1 AND d.status = 'FAILED'
  AND d.attempt_count < d.max_attempts
  AND (d.next_retry_at IS NULL OR d.next_retry_at <= now())
ORDER BY d.id;

-- 5. Atomic claim. $1: batch_no, $2: available worker capacity (1..3).
-- A single statement is one transaction in PostgreSQL. COMMIT BEFORE network I/O.
-- Acquire the SERVICE semaphore first. SKIP LOCKED does not limit network requests.
-- name: ClaimPending :many
WITH picked AS (
    SELECT d.id FROM documents d JOIN batches b ON b.id = d.batch_id
    WHERE b.batch_no = $1 AND d.status = 'PENDING'
      AND d.attempt_count < d.max_attempts
    ORDER BY d.id
    LIMIT $2
    FOR UPDATE OF d SKIP LOCKED
)
UPDATE documents d
SET status = 'PROCESSING', attempt_count = d.attempt_count + 1,
    locked_at = now(), last_error = NULL, next_retry_at = NULL, updated_at = now()
FROM picked p WHERE d.id = p.id
RETURNING d.*;

-- 6. schema.sql adds UNIQUE(callback_id), GLOBAL per Principal event stream.
-- Standalone illustration: production must combine insertion + update as in #7.
-- $1: document_id, $2: callback_id, $3: SUCCESS/FAILED, $4: payload JSON,
-- $5: attempt_count (0 = legacy), $6: message.
-- name: InsertCallbackExample :one
INSERT INTO document_callbacks (document_id, callback_id, status, payload, attempt_count, message)
VALUES ($1, $2, $3, $4::jsonb, $5, $6)
ON CONFLICT (callback_id) DO NOTHING
RETURNING id;
-- A returned row means NEW. No row means DUPLICATE: look up the original event,
-- compare document/status/attempt/message/payload, return 200 if equal, 409 otherwise.
-- Do not update a document simply because a duplicate insert returned zero rows.

-- 7. FULL CALLBACK TRANSACTION. Execute the following steps on ONE connection:
--   BEGIN; CallbackLock; check document exists and attempt_count>0;
--   ApplyCallback; inspect new/duplicate; ReadCallback to compare if duplicate;
--   COMMIT (or ROLLBACK on invalid input / conflict / any SQL error).
-- $1 for CallbackLock: document_id. Row lock serializes DIFFERENT callback IDs too.
BEGIN;

-- name: CallbackLock :one
SELECT id, status, attempt_count FROM documents WHERE id = $1 FOR UPDATE;

-- Bind $1..$6 as described in #6. Validate allowed status + attempt in the app.
-- A failure only applies to PROCESSING in the matching attempt. SUCCESS wins
-- from PROCESSING/FAILED and from PENDING after retry (attempt_count > 0).
-- name: ApplyCallback :one
WITH inserted AS (
    INSERT INTO document_callbacks
        (document_id, callback_id, status, payload, attempt_count, message)
    SELECT $1, $2, $3, $4::jsonb, $5, $6
    WHERE EXISTS (
        SELECT 1 FROM documents WHERE id = $1 AND attempt_count > 0
          AND ($5 = 0 OR $5 <= attempt_count)
    )
    ON CONFLICT (callback_id) DO NOTHING
    RETURNING id, status, attempt_count, message
), updated AS (
    UPDATE documents d
    SET status = i.status,
        last_error = CASE WHEN i.status = 'SUCCESS' THEN NULL ELSE i.message END,
        locked_at = NULL, next_retry_at = NULL, updated_at = now()
    FROM inserted i
    WHERE d.id = $1 AND d.status <> 'SUCCESS'
      AND (i.status = 'SUCCESS' OR
          (i.status = 'FAILED' AND d.status = 'PROCESSING'
           AND (i.attempt_count = 0 OR i.attempt_count = d.attempt_count)))
    RETURNING d.id
)
SELECT (SELECT id FROM inserted) AS inserted_callback_id,
       (SELECT id FROM updated) AS updated_document_id;

-- Duplicate callback comparison; $1: callback_id. If ApplyCallback inserted no
-- record AND this lookup finds none, validation failed: ROLLBACK, return 409.
-- name: ReadCallback :one
SELECT document_id, status, payload, attempt_count, message
FROM document_callbacks WHERE callback_id = $1;

-- Application must ROLLBACK instead if validation/conflict checks fail.
COMMIT;

-- 8. Candidate partial indexes: add ONLY after checking plans/workload.
-- (batch_id,status,id) already exists: equality on batch/status, then stable id.
-- Smaller hot subsets may justify these two indexes. Status changes update index
-- membership, increasing WAL/write cost. Avoid redundant indexes without evidence.
-- name: PendingIndex :exec
CREATE INDEX IF NOT EXISTS idx_documents_pending
    ON documents (batch_id, id) WHERE status = 'PENDING';

-- name: RetryIndex :exec
CREATE INDEX IF NOT EXISTS idx_documents_retryable
    ON documents (batch_id, next_retry_at, id)
    WHERE status = 'FAILED' AND attempt_count < max_attempts;

-- Extra: RetryFailed is atomic; $1: batch_no. No network call inside the transaction.
-- name: RetryFailed :many
UPDATE documents d
SET status = 'PENDING', next_retry_at = NULL, locked_at = NULL, updated_at = now()
FROM batches b
WHERE d.batch_id = b.id AND b.batch_no = $1
  AND d.status = 'FAILED' AND d.attempt_count < d.max_attempts
  AND (d.next_retry_at IS NULL OR d.next_retry_at <= now())
RETURNING d.id;

-- Extra: fencing an old Submit error. $1: id, $2: claimed attempt, $3: error text.
-- name: RecordSubmitFailure :execrows
UPDATE documents SET status = 'FAILED', last_error = $3, locked_at = NULL, updated_at = now()
WHERE id = $1 AND status = 'PROCESSING' AND attempt_count = $2;

-- Extra: reconciliation candidates; $1: lease cutoff timestamp.
-- Inspect Principal by request_id BEFORE deciding to resend or mark FAILED.
-- A lease expiring alone does not prove that Principal never accepted a document.
-- name: ExpiredProcessing :many
SELECT id, request_id, attempt_count, locked_at
FROM documents WHERE status = 'PROCESSING' AND locked_at <= $1 ORDER BY id;
