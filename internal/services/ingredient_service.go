package services

import (
	"context"
	"errors"
	"strings"

	"aumkeeper/internal/domain"
	"aumkeeper/internal/repository"
)

// IngredientService keeps the ingredient lists of made-to-order dishes
// (#1529). Callers check that the person may see and change costs.
type IngredientService struct {
	repo *repository.DishIngredientRepository
}

func NewIngredientService(repo *repository.DishIngredientRepository) *IngredientService {
	return &IngredientService{repo: repo}
}

// List returns what the dish uses.
func (s *IngredientService) List(ctx context.Context, workspaceID, dishID int) ([]domain.DishIngredient, error) {
	return s.repo.List(ctx, workspaceID, dishID)
}

// Find returns products the dish could use, or none for a blank search.
func (s *IngredientService) Find(ctx context.Context, workspaceID, dishID int, text string) ([]domain.DishIngredient, error) {
	if text = strings.TrimSpace(text); text == "" || len(text) > 100 {
		return nil, nil
	}
	return s.repo.Find(ctx, workspaceID, dishID, text)
}

// ErrIngredientUnits: units is not a whole number from 0 to 1000.
var ErrIngredientUnits = errors.New("units out of range")

// Set makes a dish use units of the ingredient; 0 removes it.
func (s *IngredientService) Set(ctx context.Context, workspaceID, dishID, ingredientID, units int, by domain.User) error {
	if units < 0 || units > domain.MaxIngredientUnits {
		return ErrIngredientUnits
	}
	if dishID <= 0 || ingredientID <= 0 {
		return repository.ErrIngredientUnusable
	}
	return s.repo.Set(ctx, workspaceID, dishID, ingredientID, units, by)
}
