package repository

import (
	"aumkeeper/internal/domain"
	"testing"
)

func TestTaskProjects(t *testing.T) {
	ctx, pool := payrollTestPool(t)
	a := newWorkspace(t, ctx, pool, "a@example.com").ID
	b := newWorkspace(t, ctx, pool, "b@example.com").ID
	repo := NewTaskRepository(New(pool))
	p := repo.(TaskProjects)
	for _, name := range []string{"Kitchen", "Floor"} {
		if err := p.AddMilestone(ctx, a, domain.TaskMilestone{Project: name, Target: "2027-02-01", Title: "Ready", Due: "2027-01-31"}); err != nil {
			t.Fatal(err)
		}
	}
	list := func() []domain.TaskMilestone {
		m, e := p.Milestones(ctx, a)
		if e != nil || len(m) != 2 {
			t.Fatal(m, e)
		}
		return m
	}
	m := list()
	task, e := repo.Create(ctx, domain.Task{WorkspaceID: a, Title: "Clean", Priority: "medium", Status: domain.TaskTodo})
	if e != nil {
		t.Fatal(e)
	}
	ids := []int{task.ID}
	if p.MoveTasks(ctx, b, ids, m[0].ID) == nil {
		t.Fatal("cross workspace move")
	}
	if rows, e := p.Milestones(ctx, b); e != nil || len(rows) > 0 {
		t.Fatal(rows, e)
	}
	other, err := repo.Create(ctx, domain.Task{WorkspaceID: b, Title: "Inspect", Priority: "medium", Status: domain.TaskTodo})
	if err != nil {
		t.Fatal(err)
	}
	if p.MoveTasks(ctx, b, []int{other.ID}, m[0].ID) == nil {
		t.Fatal("accepted another workspace's milestone")
	}
	if p.MoveTasks(ctx, a, []int{task.ID, other.ID}, m[0].ID) == nil || list()[0].Total != 0 {
		t.Fatal("mixed workspace move must fail without moving the valid task")
	}
	for i := range m {
		if e := p.MoveTasks(ctx, a, ids, m[i].ID); e != nil {
			t.Fatal(e)
		}
		rows := list()
		if rows[i].Total != 1 || rows[1-i].Total != 0 {
			t.Fatal(rows)
		}
	}
	if e := repo.Delete(ctx, a, task.ID); e != nil || list()[1].Total != 0 {
		t.Fatal(e)
	}
}
