-- PostgreSQL schema. Run once in an empty, dedicated database.
BEGIN;

CREATE TABLE batches (
    id BIGSERIAL PRIMARY KEY,
    batch_no VARCHAR(64) NOT NULL UNIQUE,
    -- Compatibility columns from the exercise; use batch_progress as source of truth.
    status VARCHAR(32) NOT NULL DEFAULT 'PENDING'
        CHECK (status IN ('PENDING', 'IN_PROGRESS', 'COMPLETED')),
    total_documents INT NOT NULL DEFAULT 0 CHECK (total_documents >= 0),
    created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT now()
);

CREATE TABLE documents (
    id BIGSERIAL PRIMARY KEY,
    batch_id BIGINT NOT NULL REFERENCES batches(id),
    document_no VARCHAR(64) NOT NULL,
    payload JSONB NOT NULL,
    status VARCHAR(16) NOT NULL DEFAULT 'PENDING'
        CHECK (status IN ('PENDING', 'PROCESSING', 'SUCCESS', 'FAILED')),
    attempt_count INT NOT NULL DEFAULT 0,
    max_attempts INT NOT NULL DEFAULT 3 CHECK (max_attempts BETWEEN 1 AND 3),
    last_error TEXT,
    next_retry_at TIMESTAMPTZ,
    -- Stable across attempts: Principal must honor this key for external deduplication.
    request_id VARCHAR(128) NOT NULL UNIQUE,
    -- Used for observation/reconciliation; NOT permission to blindly resend.
    locked_at TIMESTAMPTZ,
    created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    UNIQUE (batch_id, document_no),
    CHECK (attempt_count BETWEEN 0 AND max_attempts),
    CHECK (status <> 'PROCESSING' OR locked_at IS NOT NULL)
);

CREATE TABLE document_callbacks (
    id BIGSERIAL PRIMARY KEY,
    document_id BIGINT NOT NULL REFERENCES documents(id),
    callback_id VARCHAR(128) NOT NULL,
    status VARCHAR(16) NOT NULL CHECK (status IN ('SUCCESS', 'FAILED')),
    payload JSONB NOT NULL DEFAULT '{}'::jsonb,
    attempt_count INT NOT NULL DEFAULT 0 CHECK (attempt_count BETWEEN 0 AND 3),
    message TEXT NOT NULL DEFAULT '',
    received_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    CONSTRAINT uq_callback_id UNIQUE (callback_id)
);

CREATE INDEX idx_documents_batch_status_id ON documents (batch_id, status, id);
CREATE INDEX idx_callbacks_document ON document_callbacks (document_id, id);

-- Live aggregate avoids lost increments and cache drift on duplicate callbacks.
CREATE VIEW batch_progress AS
WITH counts AS (
    SELECT b.id, b.batch_no,
           count(d.id)::int AS total,
           count(d.id) FILTER (WHERE d.status = 'PENDING')::int AS pending,
           count(d.id) FILTER (WHERE d.status = 'PROCESSING')::int AS processing,
           count(d.id) FILTER (WHERE d.status = 'SUCCESS')::int AS success,
           count(d.id) FILTER (WHERE d.status = 'FAILED')::int AS failed,
           count(d.id) FILTER (WHERE d.status = 'FAILED'
               AND d.attempt_count < d.max_attempts)::int AS retryable_failed,
           COALESCE(bool_or(d.attempt_count > 0), false) AS started
    FROM batches b LEFT JOIN documents d ON d.batch_id = b.id
    GROUP BY b.id, b.batch_no
)
SELECT *,
       (pending + processing + retryable_failed = 0) AS done,
       CASE WHEN pending + processing + retryable_failed = 0 THEN 'COMPLETED'
            WHEN started THEN 'IN_PROGRESS' ELSE 'PENDING' END AS effective_status
FROM counts;

COMMIT;

