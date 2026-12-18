-- Pro-feature schema ported from huocai250/ARTEX-Pro (0.3.21):
--   * network-space search candidates / passive discovery / evidence reviews
--   * task run windows + audit trail
--   * redteam authorization scope snapshot
--   * finding evidence check columns + delivery reports
--   * auto-extract asset provenance columns + asset_candidates
-- Every statement is idempotent so a database previously upgraded by the Pro
-- line (which already has these tables) can still apply this migration.

-- ---------------------------------------------------------------------
-- 1. tasks: cyberspace provider selection + run window
-- ---------------------------------------------------------------------
ALTER TABLE tasks ADD COLUMN IF NOT EXISTS cyberspace_provider_ids TEXT[];
ALTER TABLE tasks ADD COLUMN IF NOT EXISTS run_window JSONB;
ALTER TABLE tasks ADD COLUMN IF NOT EXISTS run_window_revision BIGINT NOT NULL DEFAULT 0;

CREATE TABLE IF NOT EXISTS task_run_window_audit (
    task_id          BIGINT NOT NULL REFERENCES tasks(id) ON DELETE CASCADE,
    revision         BIGINT NOT NULL,
    actor            TEXT NOT NULL,
    previous_window  JSONB,
    next_window      JSONB,
    effective_at     TIMESTAMPTZ NOT NULL DEFAULT now(),
    PRIMARY KEY(task_id, revision)
);

-- ---------------------------------------------------------------------
-- 2. task_scope: provenance columns + allow source='cyberspace'
-- ---------------------------------------------------------------------
ALTER TABLE task_scope ADD COLUMN IF NOT EXISTS created_by_step TEXT NOT NULL DEFAULT '';
ALTER TABLE task_scope ADD COLUMN IF NOT EXISTS traffic_id TEXT NOT NULL DEFAULT '';
CREATE INDEX IF NOT EXISTS idx_task_scope_auto_extract ON task_scope(task_id, created_by_step)
    WHERE source='auto' AND reason LIKE 'auto_extract:%';

DO $$
BEGIN
    IF NOT EXISTS (
        SELECT 1 FROM pg_constraint
        WHERE conrelid='task_scope'::regclass
          AND conname='task_scope_source_check'
          AND pg_get_constraintdef(oid) LIKE '%''cyberspace''%'
    ) THEN
        ALTER TABLE task_scope DROP CONSTRAINT IF EXISTS task_scope_source_check;
        ALTER TABLE task_scope ADD CONSTRAINT task_scope_source_check
            CHECK (source IN ('auto','agent','manual','turbo','cyberspace'));
    END IF;
END $$;

-- ---------------------------------------------------------------------
-- 3. cyberspace evidence / candidates / passive discovery / reviews
-- ---------------------------------------------------------------------
CREATE TABLE IF NOT EXISTS task_cyberspace_evidence (
    task_id BIGINT NOT NULL,
    id UUID NOT NULL,
    asset_id BIGINT NOT NULL,
    observation JSONB NOT NULL,
    saved_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    PRIMARY KEY(task_id, id),
    FOREIGN KEY(task_id, asset_id) REFERENCES task_asset_links(task_id, asset_id) ON DELETE CASCADE
);
CREATE INDEX IF NOT EXISTS idx_task_cyberspace_evidence_asset ON task_cyberspace_evidence(task_id, asset_id);

CREATE TABLE IF NOT EXISTS task_cyberspace_candidates (
    id                 UUID NOT NULL,
    task_id            BIGINT NOT NULL REFERENCES tasks(id) ON DELETE CASCADE,
    domain             TEXT NOT NULL,
    icp                TEXT NOT NULL DEFAULT '',
    sources            TEXT[] NOT NULL DEFAULT '{}',
    relation           TEXT NOT NULL DEFAULT '',
    ownership_evidence TEXT[] NOT NULL DEFAULT '{}',
    service_hints      JSONB NOT NULL DEFAULT '[]'::jsonb,
    related_addresses  JSONB NOT NULL DEFAULT '[]'::jsonb,
    dns_evidence       JSONB NOT NULL DEFAULT '[]'::jsonb,
    waf_evidence       JSONB NOT NULL DEFAULT '{}'::jsonb,
    priority           TEXT NOT NULL DEFAULT '' CHECK (priority IN ('', 'high', 'medium', 'low')),
    assessment         TEXT NOT NULL DEFAULT '',
    handling_status    TEXT NOT NULL DEFAULT 'pending' CHECK (handling_status IN ('pending','auto_accepted','approved','rejected')),
    handling_reason    TEXT NOT NULL DEFAULT '',
    execution_mode     TEXT NOT NULL DEFAULT '' CHECK (execution_mode IN ('','full_asset','approved_services')),
    result_review_status TEXT NOT NULL DEFAULT '' CHECK (result_review_status IN ('','confirmed','follow_up')),
    result_review_reason TEXT NOT NULL DEFAULT '',
    result_reviewed_at TIMESTAMPTZ,
    result_review_history JSONB NOT NULL DEFAULT '[]'::jsonb,
    scheduled_at       TIMESTAMPTZ,
    created_at         TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at         TIMESTAMPTZ NOT NULL DEFAULT now(),
    PRIMARY KEY(task_id, id),
    UNIQUE(task_id, domain),
    CHECK (jsonb_typeof(service_hints)='array'),
    CHECK (jsonb_typeof(dns_evidence)='array'),
    CHECK (jsonb_typeof(waf_evidence)='object'),
    CHECK (jsonb_typeof(result_review_history)='array')
);
ALTER TABLE task_cyberspace_candidates ADD COLUMN IF NOT EXISTS service_hints JSONB NOT NULL DEFAULT '[]'::jsonb;
ALTER TABLE task_cyberspace_candidates ADD COLUMN IF NOT EXISTS related_addresses JSONB NOT NULL DEFAULT '[]'::jsonb;
ALTER TABLE task_cyberspace_candidates ADD COLUMN IF NOT EXISTS dns_evidence JSONB NOT NULL DEFAULT '[]'::jsonb;
ALTER TABLE task_cyberspace_candidates ADD COLUMN IF NOT EXISTS waf_evidence JSONB NOT NULL DEFAULT '{}'::jsonb;
ALTER TABLE task_cyberspace_candidates ADD COLUMN IF NOT EXISTS handling_status TEXT NOT NULL DEFAULT 'pending';
ALTER TABLE task_cyberspace_candidates ADD COLUMN IF NOT EXISTS handling_reason TEXT NOT NULL DEFAULT '';
ALTER TABLE task_cyberspace_candidates ADD COLUMN IF NOT EXISTS execution_mode TEXT NOT NULL DEFAULT '';
ALTER TABLE task_cyberspace_candidates ADD COLUMN IF NOT EXISTS result_review_status TEXT NOT NULL DEFAULT '';
ALTER TABLE task_cyberspace_candidates ADD COLUMN IF NOT EXISTS result_review_reason TEXT NOT NULL DEFAULT '';
ALTER TABLE task_cyberspace_candidates ADD COLUMN IF NOT EXISTS result_reviewed_at TIMESTAMPTZ;
ALTER TABLE task_cyberspace_candidates ADD COLUMN IF NOT EXISTS result_review_history JSONB NOT NULL DEFAULT '[]'::jsonb;
ALTER TABLE task_cyberspace_candidates ADD COLUMN IF NOT EXISTS collected_at TIMESTAMPTZ;
ALTER TABLE task_cyberspace_candidates ADD COLUMN IF NOT EXISTS last_review JSONB;
ALTER TABLE task_cyberspace_candidates DROP CONSTRAINT IF EXISTS task_cyberspace_candidates_result_review_status_check;
ALTER TABLE task_cyberspace_candidates ADD CONSTRAINT task_cyberspace_candidates_result_review_status_check
    CHECK (result_review_status IN ('','confirmed','follow_up'));
ALTER TABLE task_cyberspace_candidates DROP CONSTRAINT IF EXISTS task_cyberspace_candidates_result_review_history_check;
ALTER TABLE task_cyberspace_candidates ADD CONSTRAINT task_cyberspace_candidates_result_review_history_check
    CHECK (jsonb_typeof(result_review_history)='array');
ALTER TABLE task_cyberspace_candidates DROP CONSTRAINT IF EXISTS task_cyberspace_candidates_handling_status_check;
ALTER TABLE task_cyberspace_candidates ADD CONSTRAINT task_cyberspace_candidates_handling_status_check
    CHECK (handling_status IN ('pending','auto_accepted','approved','rejected'));
ALTER TABLE task_cyberspace_candidates DROP CONSTRAINT IF EXISTS task_cyberspace_candidates_execution_mode_check;
ALTER TABLE task_cyberspace_candidates ADD CONSTRAINT task_cyberspace_candidates_execution_mode_check
    CHECK (execution_mode IN ('','full_asset','approved_services'));
CREATE INDEX IF NOT EXISTS idx_task_cyberspace_candidates_pending
    ON task_cyberspace_candidates(task_id, scheduled_at, domain);

CREATE TABLE IF NOT EXISTS task_cyberspace_discovery_runs (
    id            BIGSERIAL PRIMARY KEY,
    task_id       BIGINT NOT NULL REFERENCES tasks(id) ON DELETE CASCADE,
    target        TEXT NOT NULL,
    providers     TEXT[] NOT NULL DEFAULT '{}',
    state         TEXT NOT NULL CHECK (state IN ('running','completed','partial','failed')),
    attempt       INTEGER NOT NULL DEFAULT 1 CHECK (attempt > 0),
    warnings      JSONB NOT NULL DEFAULT '[]'::jsonb,
    summary       JSONB NOT NULL DEFAULT '{}'::jsonb,
    last_error    TEXT NOT NULL DEFAULT '',
    started_at    TIMESTAMPTZ NOT NULL DEFAULT now(),
    completed_at  TIMESTAMPTZ,
    updated_at    TIMESTAMPTZ NOT NULL DEFAULT now(),
    CHECK (jsonb_typeof(warnings)='array'),
    CHECK (jsonb_typeof(summary)='object')
);
CREATE INDEX IF NOT EXISTS idx_task_cyberspace_discovery_runs_task
    ON task_cyberspace_discovery_runs(task_id, started_at DESC, id DESC);

CREATE TABLE IF NOT EXISTS task_cyberspace_reviews (
    task_id BIGINT NOT NULL REFERENCES tasks(id) ON DELETE CASCADE,
    id UUID NOT NULL,
    review JSONB NOT NULL,
    created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    PRIMARY KEY(task_id, id)
);

-- ---------------------------------------------------------------------
-- 4. redteam authorization scope snapshot
-- ---------------------------------------------------------------------
CREATE TABLE IF NOT EXISTS task_redteam_authorization_scopes (
    id          BIGSERIAL PRIMARY KEY,
    task_id     BIGINT NOT NULL REFERENCES tasks(id) ON DELETE CASCADE,
    kind        TEXT NOT NULL CHECK (kind IN ('root_domain','ip','cidr')),
    domain      TEXT,
    net         CIDR,
    created_at  TIMESTAMPTZ NOT NULL DEFAULT now(),
    CHECK (
        (kind = 'root_domain' AND domain IS NOT NULL AND net IS NULL)
        OR (kind IN ('ip','cidr') AND domain IS NULL AND net IS NOT NULL)
    )
);
CREATE UNIQUE INDEX IF NOT EXISTS uq_task_redteam_authorization_scope
    ON task_redteam_authorization_scopes(task_id, kind, COALESCE(domain,''), COALESCE(net::text,''));
CREATE INDEX IF NOT EXISTS idx_task_redteam_authorization_domain
    ON task_redteam_authorization_scopes(task_id, domain) WHERE kind='root_domain';
CREATE INDEX IF NOT EXISTS idx_task_redteam_authorization_net
    ON task_redteam_authorization_scopes USING GIST(net inet_ops) WHERE kind IN ('ip','cidr');

-- ---------------------------------------------------------------------
-- 5. findings: evidence check columns + delivery reports
-- ---------------------------------------------------------------------
ALTER TABLE findings ADD COLUMN IF NOT EXISTS evidence_check_status TEXT NOT NULL DEFAULT 'not_assessed';
ALTER TABLE findings ADD COLUMN IF NOT EXISTS evidence_check_note TEXT NOT NULL DEFAULT '';
ALTER TABLE findings ADD COLUMN IF NOT EXISTS evidence_quotes JSONB NOT NULL DEFAULT '[]';
-- counterevidence already exists in the BaaRai schema (reporter reasoning); keep
-- the ADD COLUMN for older databases that predate it.
ALTER TABLE findings ADD COLUMN IF NOT EXISTS counterevidence TEXT NOT NULL DEFAULT '';
ALTER TABLE findings ADD COLUMN IF NOT EXISTS evidence_version BIGINT NOT NULL DEFAULT 0;
ALTER TABLE findings ADD COLUMN IF NOT EXISTS report_evidence_version BIGINT NOT NULL DEFAULT 0;

CREATE TABLE IF NOT EXISTS finding_delivery_reports (
    task_id BIGINT NOT NULL REFERENCES tasks(id) ON DELETE CASCADE,
    finding_id BIGINT NOT NULL REFERENCES findings(id) ON DELETE CASCADE,
    content TEXT NOT NULL,
    cvss_vector TEXT NOT NULL,
    evidence_version BIGINT NOT NULL DEFAULT 0,
    created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    PRIMARY KEY(task_id, finding_id)
);

-- ---------------------------------------------------------------------
-- 6. auto-extract asset provenance + asset_candidates
-- ---------------------------------------------------------------------
ALTER TABLE assets ADD COLUMN IF NOT EXISTS source TEXT NOT NULL DEFAULT 'manual';
ALTER TABLE assets ADD COLUMN IF NOT EXISTS created_by_step TEXT NOT NULL DEFAULT '';
ALTER TABLE assets ADD COLUMN IF NOT EXISTS traffic_id TEXT NOT NULL DEFAULT '';
ALTER TABLE assets ADD COLUMN IF NOT EXISTS verified BOOLEAN NOT NULL DEFAULT true;
UPDATE assets SET source='manual' WHERE source IS NULL OR source='';
ALTER TABLE assets DROP CONSTRAINT IF EXISTS assets_source_check;
ALTER TABLE assets ADD CONSTRAINT assets_source_check
    CHECK (source IN ('manual','traffic','auto_extract'));
CREATE INDEX IF NOT EXISTS idx_assets_source_step ON assets(source, created_by_step);
CREATE INDEX IF NOT EXISTS idx_assets_source_traffic ON assets(source, traffic_id);

ALTER TABLE task_asset_links ADD COLUMN IF NOT EXISTS created_by_step TEXT NOT NULL DEFAULT '';
ALTER TABLE task_asset_links ADD COLUMN IF NOT EXISTS traffic_id TEXT NOT NULL DEFAULT '';
CREATE INDEX IF NOT EXISTS idx_task_asset_links_step ON task_asset_links(task_id, source, created_by_step);

CREATE TABLE IF NOT EXISTS asset_candidates (
    id              BIGSERIAL PRIMARY KEY,
    task_id         BIGINT NOT NULL REFERENCES tasks(id) ON DELETE CASCADE,
    kind            TEXT NOT NULL CHECK (kind IN ('domain','ip')),
    host            TEXT NOT NULL,
    root_domain     TEXT NOT NULL DEFAULT '',
    relation        TEXT NOT NULL CHECK (relation IN ('in_scope','cross_root','external')),
    status          TEXT NOT NULL DEFAULT 'pending' CHECK (status IN ('pending','confirmed','rejected','reference')),
    evidence        JSONB NOT NULL DEFAULT '[]'::jsonb,
    source          TEXT NOT NULL DEFAULT 'auto_extract',
    created_by_step TEXT NOT NULL DEFAULT '',
    traffic_id      TEXT NOT NULL DEFAULT '',
    first_seen      TIMESTAMPTZ NOT NULL DEFAULT now(),
    reviewed_at     TIMESTAMPTZ,
    updated_at      TIMESTAMPTZ NOT NULL DEFAULT now(),
    UNIQUE (task_id, kind, host)
);
CREATE INDEX IF NOT EXISTS idx_asset_candidates_task_status ON asset_candidates(task_id, status, updated_at DESC);
