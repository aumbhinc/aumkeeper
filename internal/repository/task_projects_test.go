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
		if _, err := p.AddMilestone(ctx, a, domain.TaskMilestone{Project: name, Target: "2027-02-01", Title: "Ready", Due: "2027-01-31"}); err != nil {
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

	// To-dos go in with their milestone, or nothing does.
	if e := p.AddTasks(ctx, a, m[0].ID, 0, []string{"Sweep", "Mop"}); e != nil || list()[0].Total != 2 {
		t.Fatal(e)
	}
	if p.AddTasks(ctx, b, m[0].ID, 0, []string{"Mine"}) == nil || list()[0].Total != 2 {
		t.Fatal("another workspace added a task")
	}
	late := domain.TaskMilestone{ProjectID: m[0].ProjectID, Title: "Late", Due: "2028-01-01", NewTasks: []string{"Lost"}}
	if _, e := p.AddMilestone(ctx, a, late); e == nil {
		t.Fatal("milestone after the project target")
	}
	if _, e := p.AddMilestone(ctx, a, domain.TaskMilestone{Project: "Bad", Target: "2027-02-01", Title: "Ready", Due: "2027-01-31", NewTasks: []string{"ok", "bad\x00"}}); e == nil {
		t.Fatal("a refused to-do should refuse the project")
	}
	list() // still two milestones
}
