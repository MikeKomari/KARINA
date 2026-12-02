-- Delivery-address constraint (THREAT-MODEL T-12, decided after Phase 0).
-- Mandates from canonical version 2 sign the only address goods may be shipped to;
-- every authorization request names where it ships, and the PEP compares the two.

ALTER TABLE principal ADD COLUMN default_delivery_address text;

ALTER TABLE mandate ADD COLUMN delivery_address text NOT NULL DEFAULT '';
ALTER TABLE mandate ADD CONSTRAINT mandate_v2_has_address CHECK (version < 2 OR length(delivery_address) >= 5);

ALTER TABLE authorization_request ADD COLUMN delivery_address text NOT NULL DEFAULT '';

ALTER TABLE decision_reason DROP CONSTRAINT decision_reason_code_check;
ALTER TABLE decision_reason ADD CONSTRAINT decision_reason_code_check CHECK (code IN ('MANDATE_NOT_FOUND',
    'MANDATE_EXPIRED', 'MANDATE_REVOKED', 'MANDATE_QUOTA_EXHAUSTED', 'SIGNATURE_INVALID', 'NONCE_REPLAYED',
    'MERCHANT_NOT_ALLOWED', 'CATEGORY_NOT_ALLOWED', 'AMOUNT_EXCEEDS_CAP', 'TOTAL_EXCEEDS_CAP', 'OUTSIDE_TIME_WINDOW',
    'AGENT_NOT_BOUND', 'DELIVERY_ADDRESS_NOT_ALLOWED'));
