-- Books 03 (#575): who posted a journal and which posted journal it
-- reverses. Both are set when the journal is created; posted journals stay
-- immutable (000030, 000042), so neither can change afterwards. posted_by
-- has no foreign key on purpose: removing a user must not need to touch a
-- posted journal. reverses_journal_id must name a journal of the same
-- workspace.
ALTER TABLE accounting_journals
    ADD COLUMN posted_by BIGINT CHECK (posted_by > 0),
    ADD COLUMN reverses_journal_id BIGINT,
    ADD CONSTRAINT accounting_journals_reverses_fk
        FOREIGN KEY (workspace_id, reverses_journal_id) REFERENCES accounting_journals(workspace_id, id),
    ADD CONSTRAINT accounting_journals_reverses_other CHECK (reverses_journal_id IS DISTINCT FROM id);
CREATE INDEX accounting_journals_reverses_idx ON accounting_journals(workspace_id, reverses_journal_id)
    WHERE reverses_journal_id IS NOT NULL;
