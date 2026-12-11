package handlers

import "aumkeeper/internal/domain"

// The existing tests cover the trial and paid plans, which early access
// switches off. Early access has its own tests.
func init() { domain.EarlyAccess = false }
