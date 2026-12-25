-- Stable identity for prepared prospect workspaces (#1107, review on #1115).
-- prospect_key is a hash of the business's name and address as the reviewed
-- draft gave them. It is set once, when the workspace is prepared from a
-- draft, and never changes when an admin edits the name or address, so a
-- retry or a second admin always finds the same workspace. One workspace per
-- key, ever: a business that has since been claimed is not prepared again.
ALTER TABLE workspaces ADD COLUMN prospect_key TEXT;
CREATE UNIQUE INDEX ux_workspaces_prospect_key ON workspaces(prospect_key) WHERE prospect_key IS NOT NULL;
