CREATE TABLE task_projects (
    id BIGSERIAL PRIMARY KEY,
    workspace_id BIGINT NOT NULL REFERENCES workspaces(id) ON DELETE CASCADE,
    title TEXT NOT NULL,
    target DATE NOT NULL,
    UNIQUE (workspace_id, id)
);
CREATE TABLE task_milestones (
    id BIGSERIAL PRIMARY KEY,
    workspace_id BIGINT NOT NULL,
    project_id BIGINT NOT NULL,
    title TEXT NOT NULL,
    due DATE NOT NULL,
    UNIQUE (workspace_id, id),
    FOREIGN KEY (workspace_id, project_id) REFERENCES task_projects(workspace_id,id) ON DELETE CASCADE
);
ALTER TABLE tasks ADD COLUMN milestone_id BIGINT,
    ADD FOREIGN KEY (workspace_id,milestone_id) REFERENCES task_milestones(workspace_id,id);
CREATE INDEX tasks_milestone ON tasks(workspace_id,milestone_id) WHERE milestone_id IS NOT NULL;
