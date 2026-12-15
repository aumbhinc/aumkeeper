-- What the owner approved when an assistant draft was posted (#567): who
-- approved it, the draft version, the priced lines and totals they saw,
-- and the order it placed. Written once, with the move to 'posted'.
ALTER TABLE assistant_drafts ADD COLUMN IF NOT EXISTS approval jsonb;
