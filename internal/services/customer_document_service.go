package services

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"fmt"
	"net/http"
	"path"
	"strings"
	"time"
	"unicode/utf8"

	"aumkeeper/internal/domain"
	"aumkeeper/internal/repository"
)

// MaxCustomerDocBytes is the largest document file: 10 MB.
const MaxCustomerDocBytes = 10 << 20

// DocRequestLife is how long a customer's upload link works.
const DocRequestLife = 14 * 24 * time.Hour

var (
	ErrCustomerDocNotFound = errors.New("customer document not found")
	ErrDocRequestNotFound  = errors.New("document request not found")
)

// CustomerDocInput is a document being added, before it is checked.
type CustomerDocInput struct {
	WorkspaceID, CustomerID int
	Kind, Title, Number     string
	State, ExpiresOn        string // "California", "2027-06-30"
	FileName                string
	Data                    []byte
}

// CustomerDocService keeps customers' documents: resale certificates and
// the rest, and links customers use to upload them.
type CustomerDocService struct {
	repo   repository.CustomerDocumentRepository
	now    func() time.Time
	random func([]byte) (int, error)
}

func NewCustomerDocService(repo repository.CustomerDocumentRepository) *CustomerDocService {
	return &CustomerDocService{repo: repo, now: time.Now, random: rand.Read}
}

// DocContentType returns the type of an allowed document file (PDF, JPEG,
// PNG, WebP, HEIC) from its bytes, or "" for anything else.
func DocContentType(data []byte) string {
	switch t := http.DetectContentType(data); t {
	case "application/pdf", "image/jpeg", "image/png", "image/webp":
		return t
	}
	// iPhone photos: an ISO media file whose brand is HEIC.
	if len(data) >= 12 && bytes.Equal(data[4:8], []byte("ftyp")) {
		switch string(data[8:12]) {
		case "heic", "heix", "mif1", "heim", "heis":
			return "image/heic"
		}
	}
	return ""
}

func (s *CustomerDocService) check(in CustomerDocInput) (domain.CustomerDocument, TaskErrors) {
	errs := TaskErrors{}
	d := domain.CustomerDocument{
		WorkspaceID: in.WorkspaceID, CustomerID: in.CustomerID, Kind: in.Kind,
		Title:        strings.Join(strings.Fields(in.Title), " "),
		Number:       strings.Join(strings.Fields(in.Number), " "),
		IssuingState: strings.TrimSpace(in.State),
	}
	if !domain.ValidCustomerDocKind(d.Kind) {
		errs["kind"] = "Choose what kind of document this is."
	}
	if utf8.RuneCountInString(d.Title) > 120 {
		errs["title"] = "Keep the name to 120 characters."
	}
	if utf8.RuneCountInString(d.Number) > 60 {
		errs["number"] = "Keep the number to 60 characters."
	}
	if d.IssuingState != "" && !contains(USStates, d.IssuingState) {
		errs["state"] = "Choose a US state."
	}
	if e := strings.TrimSpace(in.ExpiresOn); e != "" {
		t, err := time.Parse(time.DateOnly, e)
		if err != nil || t.Year() < 2000 || t.Year() > 2100 {
			errs["expires"] = "Enter a date like 2027-06-30."
		} else {
			d.ExpiresOn = &t
		}
	}
	switch {
	case len(in.Data) == 0:
		errs["file"] = "Choose a PDF or a photo of the document."
	case len(in.Data) > MaxCustomerDocBytes:
		errs["file"] = "That file is over 10 MB. Try a smaller PDF or photo."
	default:
		if d.ContentType = DocContentType(in.Data); d.ContentType == "" {
			errs["file"] = "Upload a PDF or a photo (JPEG, PNG, WebP or HEIC)."
		}
	}
	name := path.Base(strings.ReplaceAll(in.FileName, `\`, "/"))
	if name == "." || name == "/" {
		name = ""
	}
	if utf8.RuneCountInString(name) > 160 {
		name = string([]rune(name)[:160])
	}
	d.FileName = name
	return d, errs
}

// Add stores a document uploaded by the business.
func (s *CustomerDocService) Add(ctx context.Context, in CustomerDocInput, userID int) (int, error) {
	d, errs := s.check(in)
	if len(errs) > 0 {
		return 0, errs
	}
	id, err := s.repo.Add(ctx, d, in.Data, userID)
	if errors.Is(err, repository.ErrNotFound) {
		return 0, ErrCustomerNotFound
	}
	return id, err
}

// List returns a customer's documents, resale certificates first.
func (s *CustomerDocService) List(ctx context.Context, workspaceID, customerID int) ([]domain.CustomerDocument, error) {
	return s.repo.List(ctx, workspaceID, customerID)
}

// ResaleStatuses returns each customer's resale certificate status.
func (s *CustomerDocService) ResaleStatuses(ctx context.Context, workspaceID int, customerIDs []int) (map[int]string, error) {
	out := make(map[int]string, len(customerIDs))
	if len(customerIDs) == 0 {
		return out, nil
	}
	docs, err := s.repo.ResaleFor(ctx, workspaceID, customerIDs)
	if err != nil {
		return nil, err
	}
	for _, id := range customerIDs {
		out[id] = domain.ResaleStatus(docs[id], s.now())
	}
	return out, nil
}

// File returns a document with its bytes.
func (s *CustomerDocService) File(ctx context.Context, workspaceID, customerID, id int) (domain.CustomerDocument, []byte, error) {
	d, data, err := s.repo.File(ctx, workspaceID, customerID, id)
	if errors.Is(err, repository.ErrNotFound) {
		return d, nil, ErrCustomerDocNotFound
	}
	return d, data, err
}

// SetVerified marks a document as checked (or not) by userID.
func (s *CustomerDocService) SetVerified(ctx context.Context, workspaceID, customerID, id, userID int, verified bool) error {
	err := s.repo.SetVerified(ctx, workspaceID, customerID, id, userID, verified)
	if errors.Is(err, repository.ErrNotFound) {
		return ErrCustomerDocNotFound
	}
	return err
}

// Delete removes a document.
func (s *CustomerDocService) Delete(ctx context.Context, workspaceID, customerID, id int) error {
	err := s.repo.Delete(ctx, workspaceID, customerID, id)
	if errors.Is(err, repository.ErrNotFound) {
		return ErrCustomerDocNotFound
	}
	return err
}

// Request creates an upload link for a customer and returns its token.
func (s *CustomerDocService) Request(ctx context.Context, workspaceID, customerID, userID int, kinds []string, message string) (string, error) {
	seen := map[string]bool{}
	var clean []string
	for _, k := range kinds {
		if domain.ValidCustomerDocKind(k) && !seen[k] {
			seen[k] = true
			clean = append(clean, k)
		}
	}
	if len(clean) == 0 {
		return "", TaskErrors{"kinds": "Choose at least one document to ask for."}
	}
	message = strings.TrimSpace(message)
	if utf8.RuneCountInString(message) > 500 {
		return "", TaskErrors{"message": "Keep the note to 500 characters."}
	}
	b := make([]byte, 32)
	if _, err := s.random(b); err != nil {
		return "", fmt.Errorf("random token: %w", err)
	}
	token := base64.RawURLEncoding.EncodeToString(b)
	sum := sha256.Sum256([]byte(token))
	_, err := s.repo.CreateRequest(ctx, domain.CustomerDocRequest{
		WorkspaceID: workspaceID, CustomerID: customerID, Kinds: clean, Message: message,
		ExpiresAt: s.now().Add(DocRequestLife),
	}, sum[:], userID)
	if errors.Is(err, repository.ErrNotFound) {
		return "", ErrCustomerNotFound
	}
	return token, err
}

// Requests lists a customer's open upload links.
func (s *CustomerDocService) Requests(ctx context.Context, workspaceID, customerID int) ([]domain.CustomerDocRequest, error) {
	return s.repo.Requests(ctx, workspaceID, customerID, s.now())
}

// CancelRequest stops an upload link from working.
func (s *CustomerDocService) CancelRequest(ctx context.Context, workspaceID, customerID, id int) error {
	err := s.repo.CancelRequest(ctx, workspaceID, customerID, id)
	if errors.Is(err, repository.ErrNotFound) {
		return ErrDocRequestNotFound
	}
	return err
}

// OpenRequest returns the live request for a link token, with the
// business's and the customer's names.
func (s *CustomerDocService) OpenRequest(ctx context.Context, token string) (domain.CustomerDocRequest, string, string, error) {
	hash, ok := hashToken(token)
	if !ok {
		return domain.CustomerDocRequest{}, "", "", ErrDocRequestNotFound
	}
	q, business, customer, err := s.repo.RequestByToken(ctx, hash, s.now())
	if errors.Is(err, repository.ErrNotFound) {
		return q, "", "", ErrDocRequestNotFound
	}
	return q, business, customer, err
}

// AddFromRequest stores a document the customer uploaded through a link.
func (s *CustomerDocService) AddFromRequest(ctx context.Context, q domain.CustomerDocRequest, in CustomerDocInput) error {
	in.WorkspaceID, in.CustomerID = q.WorkspaceID, q.CustomerID
	asked := false
	for _, k := range q.Kinds {
		asked = asked || k == in.Kind
	}
	d, errs := s.check(in)
	if !asked {
		errs["kind"] = "Choose one of the documents asked for."
	}
	if len(errs) > 0 {
		return errs
	}
	_, err := s.repo.AddFromRequest(ctx, q.ID, d, in.Data, s.now())
	if errors.Is(err, repository.ErrNotFound) {
		return ErrDocRequestNotFound
	}
	return err
}
