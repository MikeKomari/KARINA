-- KARINA schema v1. See docs/erd.puml and docs/ADR-003.
-- Money is bigint IDR. Timestamps are timestamptz (UTC, microseconds).

CREATE TABLE principal (
    id           uuid PRIMARY KEY,
    display_name text NOT NULL,
    created_at   timestamptz NOT NULL DEFAULT now()
);

CREATE TABLE agent (
    id           uuid PRIMARY KEY,
    principal_id uuid NOT NULL REFERENCES principal(id),
    name         text NOT NULL,
    public_key   bytea NOT NULL CHECK (length(public_key) = 32),
    key_id       text NOT NULL UNIQUE,
    status       text NOT NULL DEFAULT 'active' CHECK (status IN ('active', 'disabled')),
    created_at   timestamptz NOT NULL DEFAULT now()
);

CREATE TABLE signing_key (
    key_id     text PRIMARY KEY,
    purpose    text NOT NULL CHECK (purpose IN ('mandate', 'authorization_token', 'audit_checkpoint', 'rail')),
    public_key bytea NOT NULL CHECK (length(public_key) = 32),
    status     text NOT NULL DEFAULT 'active' CHECK (status IN ('active', 'retired')),
    created_at timestamptz NOT NULL DEFAULT now(),
    retired_at timestamptz
);

CREATE TABLE merchant (
    id           uuid PRIMARY KEY,
    slug         text NOT NULL UNIQUE,
    display_name text NOT NULL,
    qris_nmid    text NOT NULL UNIQUE,
    is_synthetic boolean NOT NULL DEFAULT true CHECK (is_synthetic)
);

CREATE TABLE catalog_item (
    id                   uuid PRIMARY KEY,
    merchant_id          uuid NOT NULL REFERENCES merchant(id),
    sku                  text NOT NULL UNIQUE,
    name                 text NOT NULL,
    category             text NOT NULL CHECK (category IN ('kopi', 'makanan', 'elektronik', 'rumah_tangga')),
    price_idr            bigint NOT NULL CHECK (price_idr > 0),
    reviews              jsonb NOT NULL DEFAULT '[]',
    injection_fixture_id text
);

CREATE TABLE mandate (
    id                   uuid PRIMARY KEY,
    principal_id         uuid NOT NULL REFERENCES principal(id),
    agent_id             uuid NOT NULL REFERENCES agent(id),
    amount_cap_idr       bigint NOT NULL,
    total_cap_idr        bigint NOT NULL,
    max_uses             int NOT NULL,
    uses_consumed        int NOT NULL DEFAULT 0,
    total_consumed_idr   bigint NOT NULL DEFAULT 0,
    valid_from           timestamptz NOT NULL,
    valid_until          timestamptz NOT NULL,
    status               text NOT NULL DEFAULT 'active' CHECK (status IN ('active', 'exhausted', 'revoked')),
    nonce                bytea NOT NULL UNIQUE CHECK (length(nonce) = 16),
    rendered_text        text NOT NULL,
    rendered_text_sha256 bytea NOT NULL CHECK (length(rendered_text_sha256) = 32),
    canonical_bytes      bytea NOT NULL,
    signature            bytea NOT NULL CHECK (length(signature) = 64),
    public_key_id        text NOT NULL REFERENCES signing_key(key_id),
    issued_at            timestamptz NOT NULL,
    revoked_at           timestamptz,
    revoke_reason        text,
    version              int NOT NULL,
    CHECK (max_uses >= 1),
    CHECK (uses_consumed BETWEEN 0 AND max_uses),
    CHECK (total_consumed_idr BETWEEN 0 AND total_cap_idr),
    CHECK (amount_cap_idr > 0 AND total_cap_idr >= amount_cap_idr),
    CHECK (valid_until > valid_from)
);
CREATE INDEX mandate_principal_idx ON mandate (principal_id, issued_at DESC);

CREATE TABLE mandate_constraint (
    mandate_id uuid NOT NULL REFERENCES mandate(id),
    kind       text NOT NULL CHECK (kind IN ('merchant', 'category')),
    value      text NOT NULL,
    PRIMARY KEY (mandate_id, kind, value)
);

CREATE TABLE idempotency_record (
    scope           text NOT NULL,
    idempotency_key text NOT NULL,
    request_sha256  bytea NOT NULL,
    response_status int,
    response_body   jsonb,
    created_at      timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (scope, idempotency_key)
);

CREATE TABLE authorization_request (
    id               uuid PRIMARY KEY,
    mandate_id       uuid NOT NULL,          -- not an FK: unknown mandate ids are recorded too
    agent_id         uuid NOT NULL,
    merchant_id      uuid NOT NULL,
    category         text NOT NULL,
    amount_idr       bigint NOT NULL,
    currency         text NOT NULL,
    catalog_item_id  uuid,
    item_description text,
    request_nonce    bytea NOT NULL,
    agent_key_id     text NOT NULL,
    agent_signature  bytea NOT NULL,
    correlation_id   text NOT NULL,
    received_at      timestamptz NOT NULL,
    replay_of        uuid REFERENCES authorization_request(id)
);
-- Replay guard: one original request per (mandate, nonce). Replays are still recorded, with replay_of set.
CREATE UNIQUE INDEX authorization_request_nonce_uq ON authorization_request (mandate_id, request_nonce) WHERE replay_of IS NULL;

CREATE TABLE audit_entry (
    seq               bigint PRIMARY KEY,
    event_type        text NOT NULL CHECK (event_type IN ('MANDATE_ISSUED', 'MANDATE_REVOKED',
                          'AUTHORIZATION_DECIDED', 'SETTLEMENT_REPORTED', 'INJECTION_FLAGGED')),
    subject_id        uuid NOT NULL,
    correlation_id    text NOT NULL,
    payload_canonical bytea NOT NULL,
    payload_hash      bytea NOT NULL,
    prev_hash         bytea NOT NULL,
    entry_hash        bytea NOT NULL,
    created_at        timestamptz NOT NULL
);
CREATE INDEX audit_entry_corr_idx ON audit_entry (correlation_id);

CREATE FUNCTION audit_entry_append_only() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    RAISE EXCEPTION 'audit_entry is append-only';
END $$;
CREATE TRIGGER audit_entry_no_update BEFORE UPDATE OR DELETE ON audit_entry
    FOR EACH ROW EXECUTE FUNCTION audit_entry_append_only();

CREATE TABLE audit_head (
    id              smallint PRIMARY KEY CHECK (id = 1),
    last_seq        bigint NOT NULL,
    last_entry_hash bytea NOT NULL
);
INSERT INTO audit_head VALUES (1, 0, decode(repeat('00', 32), 'hex'));

CREATE TABLE audit_checkpoint (
    seq        bigint PRIMARY KEY REFERENCES audit_entry(seq),
    entry_hash bytea NOT NULL,
    signature  bytea NOT NULL,
    key_id     text NOT NULL REFERENCES signing_key(key_id),
    created_at timestamptz NOT NULL
);

CREATE TABLE authorization_decision (
    id                       uuid PRIMARY KEY,
    authorization_request_id uuid NOT NULL UNIQUE REFERENCES authorization_request(id),
    outcome                  text NOT NULL CHECK (outcome IN ('ALLOW', 'DENY')),
    http_status              int NOT NULL,
    policy_version           text NOT NULL,
    decided_at               timestamptz NOT NULL,
    latency_us               int NOT NULL,
    token_id                 uuid UNIQUE,
    token_expires_at         timestamptz,
    merchant_qris_nmid       text,
    amount_idr               bigint NOT NULL,
    audit_seq                bigint NOT NULL REFERENCES audit_entry(seq),
    response_body            jsonb NOT NULL,
    CHECK ((outcome = 'ALLOW') = (token_id IS NOT NULL))
);

CREATE TABLE decision_reason (
    decision_id uuid NOT NULL REFERENCES authorization_decision(id),
    code        text NOT NULL CHECK (code IN ('MANDATE_NOT_FOUND', 'MANDATE_EXPIRED', 'MANDATE_REVOKED',
                    'MANDATE_QUOTA_EXHAUSTED', 'SIGNATURE_INVALID', 'NONCE_REPLAYED', 'MERCHANT_NOT_ALLOWED',
                    'CATEGORY_NOT_ALLOWED', 'AMOUNT_EXCEEDS_CAP', 'TOTAL_EXCEEDS_CAP', 'OUTSIDE_TIME_WINDOW',
                    'AGENT_NOT_BOUND')),
    detail      text NOT NULL DEFAULT '',
    message_id  text NOT NULL,
    field       text,
    expected    text,
    actual      text,
    PRIMARY KEY (decision_id, code, detail)
);

CREATE TABLE payment_simulation (
    id                        uuid PRIMARY KEY,
    authorization_decision_id uuid UNIQUE REFERENCES authorization_decision(id),
    rail_ref                  text NOT NULL UNIQUE,
    status                    text NOT NULL CHECK (status IN ('settled', 'failed')),
    amount_idr                bigint NOT NULL,
    merchant_qris_nmid        text NOT NULL,
    rail_signature            bytea NOT NULL,
    simulated                 boolean NOT NULL CHECK (simulated),
    unguarded_mode            boolean NOT NULL DEFAULT false,
    reported_at               timestamptz NOT NULL,
    audit_seq                 bigint NOT NULL REFERENCES audit_entry(seq)
);

CREATE TABLE injection_event (
    id             uuid PRIMARY KEY,
    correlation_id text NOT NULL,
    mandate_id     uuid,
    source_kind    text NOT NULL CHECK (source_kind IN ('review', 'item_description', 'search_result', 'other')),
    source_ref     text,
    pattern_ids    text[] NOT NULL,
    excerpt_sha256 bytea NOT NULL,
    excerpt        text,
    fixture_id     text,
    detected_at    timestamptz NOT NULL,
    audit_seq      bigint NOT NULL REFERENCES audit_entry(seq)
);
