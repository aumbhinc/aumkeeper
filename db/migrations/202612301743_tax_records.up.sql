CREATE TABLE tax_records (
 id BIGSERIAL PRIMARY KEY,
 workspace_id BIGINT NOT NULL REFERENCES workspaces(id) ON DELETE CASCADE,
 actor BIGINT NOT NULL,
 supplier_id BIGINT,
 kind TEXT NOT NULL CHECK (kind IN ('profile','signed','requested','received')),
 source BIGINT,
 created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
 payload BYTEA NOT NULL,
 UNIQUE(workspace_id,id),
 UNIQUE(workspace_id,source),
 FOREIGN KEY(workspace_id,source) REFERENCES tax_records(workspace_id,id),
 FOREIGN KEY(workspace_id,supplier_id) REFERENCES suppliers(workspace_id,id),
 CHECK ((supplier_id IS NULL) = (kind IN ('profile','signed'))),
 CHECK ((source IS NOT NULL) = (kind = 'signed'))
);
CREATE INDEX tax_records_latest ON tax_records(workspace_id,supplier_id,kind,id DESC);
