-- Custom domain claims (#1069, review #1058).
--
-- A hostname is held only once ownership is proven (verified or active),
-- so a pending or failed claim by someone who does not control the DNS can
-- never block the real owner: several workspaces may be pending on one
-- hostname, and the first to prove the TXT record wins.
--
-- A workspace has at most one live domain (pending, verified or active),
-- the plan limit for Intelligent and Specialist, enforced by the database
-- so concurrent adds cannot exceed it.
DROP INDEX IF EXISTS storefront_domains_hostname_live;
CREATE UNIQUE INDEX storefront_domains_hostname_proven
    ON storefront_domains (hostname) WHERE status IN ('verified', 'active');
CREATE UNIQUE INDEX storefront_domains_one_per_workspace
    ON storefront_domains (workspace_id) WHERE status IN ('pending', 'verified', 'active');
