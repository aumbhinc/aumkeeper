-- Pricing notices (#145, Founder Executive Order 021).
--
-- One row per business that has been emailed the pricing notice. The primary
-- key lets a send be claimed before it goes out, so a business is emailed at
-- most once even if two admins or two machines act at the same time.
-- pricing_starts_on is the date promised in that email; early access does not
-- end before the latest one.
CREATE TABLE pricing_notices (
    workspace_id      BIGINT      PRIMARY KEY REFERENCES workspaces(id) ON DELETE CASCADE,
    sent_at           TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    sent_by           BIGINT      REFERENCES users(id) ON DELETE SET NULL,
    pricing_starts_on DATE        NOT NULL
);
