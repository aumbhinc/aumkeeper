package services

import (
	"context"

	"aumkeeper/internal/domain"
)

// Users returns one page (from 1) of people matching search, and whether
// there is another page. Callers check that the user is AumKeeper staff.
func (s *AdminService) Users(ctx context.Context, search string, page int) ([]domain.AdminUser, bool, error) {
	users, err := s.repo.Users(ctx, s.now(), search,
		domain.AdminUsersPerPage+1, (page-1)*domain.AdminUsersPerPage)
	if err != nil || len(users) <= domain.AdminUsersPerPage {
		return users, false, err
	}
	return users[:domain.AdminUsersPerPage], true, nil
}
