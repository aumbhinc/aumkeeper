package repository

import "fmt"

// BatchError is returned by a CreateMany when one item fails: nothing in
// the batch was saved. Index is the failed item's position; Err is the
// reason a single Create would have returned.
type BatchError struct {
	Index int
	Err   error
}

func (e *BatchError) Error() string { return fmt.Sprintf("item %d: %v", e.Index, e.Err) }

func (e *BatchError) Unwrap() error { return e.Err }
