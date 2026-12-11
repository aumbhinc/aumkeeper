package domain

import "time"

// TaskComment is one note on a task, from the person doing it or a manager.
type TaskComment struct {
	ID        int
	TaskID    int
	Author    string
	Body      string
	CreatedAt time.Time
}
