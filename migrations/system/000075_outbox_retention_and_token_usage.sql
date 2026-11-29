-- Delivered outbox events are pruned once they have left the realtime replay
-- window and are older than the outbox retention. The pass walks delivered
-- markers oldest first; pending and dead deliveries are not in this index, so
-- they are never scanned and never removed by retention.
CREATE INDEX outbox_delivery_delivered_idx
    ON pgbase_meta.outbox_delivery (delivered_at, event_id)
    WHERE delivered_at IS NOT NULL;

-- Last use of a service token is recorded apart from the token row. Request
-- authorization takes a share lock on the token row inside the protected
-- operation's transaction, and revocation updates it; keeping the throttled
-- usage write on its own row means it never waits behind either of them.
CREATE TABLE pgbase_meta.service_token_usage (
    token_id uuid PRIMARY KEY REFERENCES pgbase_meta.service_tokens(id) ON DELETE CASCADE,
    last_used_at timestamptz NOT NULL
);
