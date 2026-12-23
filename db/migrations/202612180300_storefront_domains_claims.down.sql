-- Back to one row per hostname in any status but removed. Where several
-- claims share a hostname, the proven one (else the oldest) stays and the
-- others are marked removed, keeping their history.
DROP INDEX IF EXISTS storefront_domains_one_per_workspace;
DROP INDEX IF EXISTS storefront_domains_hostname_proven;
UPDATE storefront_domains d SET status = 'removed', updated_at = now()
WHERE d.status <> 'removed' AND d.id <> (
    SELECT o.id FROM storefront_domains o
    WHERE o.hostname = d.hostname AND o.status <> 'removed'
    ORDER BY (o.status IN ('verified', 'active')) DESC, o.id
    LIMIT 1);
CREATE UNIQUE INDEX storefront_domains_hostname_live
    ON storefront_domains (hostname) WHERE status <> 'removed';
