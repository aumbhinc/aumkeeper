package services

import (
	"bytes"
	"context"
	"errors"
	"image"
	"net/http"
	"net/url"
	"strings"
	"unicode/utf8"

	"aumkeeper/internal/domain"
	"aumkeeper/internal/repository"
)

// Task media limits.
const (
	MaxTaskMedia       = 6        // items per task
	MaxTaskPhotoBytes  = 15 << 20 // as uploaded; stored photos are shrunk
	MaxTaskVideoBytes  = 50 << 20
	TaskPhotoSide      = 2000 // pixels: photos are stored at most this wide or tall
	taskPhotoKeepBytes = 1 << 20
)

// ErrMediaNotFound means the photo, video or link isn't on that task.
var ErrMediaNotFound = errors.New("task media not found")

// MediaError is a problem with an attachment, worded for the person who
// chose it.
type MediaError struct{ Msg string }

func (e *MediaError) Error() string { return e.Msg }

// PreparedMedia is a checked attachment, ready to save.
type PreparedMedia struct {
	Kind        string
	Title       string
	URL         string
	ContentType string
	Data        []byte
}

// WithMedia lets the service store photos, videos and links on tasks.
func (s *TaskService) WithMedia(repo repository.TaskMediaRepository) *TaskService {
	s.media = repo
	return s
}

// HasMedia reports whether task media is available.
func (s *TaskService) HasMedia() bool { return s != nil && s.media != nil }

// CheckUpload checks an uploaded photo or video. The type comes from the
// file's contents, never its name. Big photos are shrunk.
func CheckUpload(data []byte) (PreparedMedia, error) {
	if len(data) == 0 {
		return PreparedMedia{}, &MediaError{"That file is empty. Choose another photo or video."}
	}
	if vt := videoType(data); vt != "" {
		if len(data) > MaxTaskVideoBytes {
			return PreparedMedia{}, &MediaError{"Videos can be up to 50 MB. Record a shorter clip (about a minute or less) or add a link instead."}
		}
		return PreparedMedia{Kind: domain.MediaVideo, ContentType: vt, Data: data}, nil
	}
	ct := http.DetectContentType(data)
	format, ok := allowedImageTypes[ct]
	if !ok {
		return PreparedMedia{}, &MediaError{"Choose a photo (JPEG, PNG, GIF or WebP) or a video (MP4, MOV or WebM)."}
	}
	if len(data) > MaxTaskPhotoBytes {
		return PreparedMedia{}, &MediaError{"Photos can be up to 15 MB. Choose a smaller one."}
	}
	cfg, got, err := image.DecodeConfig(bytes.NewReader(data))
	if err != nil || got != format || cfg.Width <= 0 || cfg.Height <= 0 {
		return PreparedMedia{}, &MediaError{"This photo could not be read. Try taking it again or saving it as a JPEG."}
	}
	if cfg.Width > MaxProductImageSide || cfg.Height > MaxProductImageSide {
		return PreparedMedia{}, &MediaError{"Photos can be up to 8000 × 8000 pixels."}
	}
	if len(data) > taskPhotoKeepBytes || cfg.Width > TaskPhotoSide || cfg.Height > TaskPhotoSide {
		if small, err := shrinkJPEG(data, TaskPhotoSide); err == nil && len(small) < len(data) {
			data, ct = small, "image/jpeg"
		}
	}
	return PreparedMedia{Kind: domain.MediaPhoto, ContentType: ct, Data: data}, nil
}

// videoType is the content type of an MP4, QuickTime (.mov) or WebM
// video, or "".
func videoType(data []byte) string {
	if len(data) >= 12 && string(data[4:8]) == "ftyp" {
		if string(data[8:12]) == "qt  " {
			return "video/quicktime"
		}
		return "video/mp4"
	}
	if http.DetectContentType(data) == "video/webm" {
		return "video/webm"
	}
	return ""
}

// CheckLink checks a link to a video or document. The title defaults to
// the site's name.
func CheckLink(raw, title string) (PreparedMedia, error) {
	raw = strings.TrimSpace(raw)
	if raw != "" && !strings.Contains(raw, "://") {
		raw = "https://" + raw
	}
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" || !strings.Contains(u.Host, ".") || len(raw) > 2000 {
		return PreparedMedia{}, &MediaError{"Enter a full link, like https://youtube.com/watch?v=…"}
	}
	title = strings.Join(strings.Fields(title), " ")
	if utf8.RuneCountInString(title) > 120 {
		return PreparedMedia{}, &MediaError{"Keep the link's name under 120 characters."}
	}
	if title == "" {
		title = strings.TrimPrefix(u.Hostname(), "www.")
	}
	return PreparedMedia{Kind: domain.MediaLink, Title: title, URL: u.String()}, nil
}

// AddMedia attaches checked media to a task, up to MaxTaskMedia in all.
func (s *TaskService) AddMedia(ctx context.Context, workspaceID, taskID, userID int, items []PreparedMedia) error {
	if !s.HasMedia() {
		return errors.New("task media is not available")
	}
	if len(items) == 0 {
		return nil
	}
	have, err := s.media.CountMedia(ctx, workspaceID, taskID)
	if err != nil {
		return err
	}
	if have+len(items) > MaxTaskMedia {
		return &MediaError{"A task can have up to 6 photos, videos and links."}
	}
	for _, it := range items {
		_, err := s.media.AddMedia(ctx, domain.TaskMedia{
			WorkspaceID: workspaceID, TaskID: taskID, Kind: it.Kind, Title: it.Title, URL: it.URL,
			ContentType: it.ContentType, CreatedBy: userID,
		}, it.Data)
		if errors.Is(err, repository.ErrNotFound) {
			return ErrTaskNotFound
		}
		if err != nil {
			return err
		}
	}
	return nil
}

// MediaFor returns the media of these tasks, by task ID.
func (s *TaskService) MediaFor(ctx context.Context, workspaceID int, taskIDs []int) (map[int][]domain.TaskMedia, error) {
	if !s.HasMedia() {
		return map[int][]domain.TaskMedia{}, nil
	}
	return s.media.MediaFor(ctx, workspaceID, taskIDs)
}

// MediaFile returns a photo or video to show.
func (s *TaskService) MediaFile(ctx context.Context, workspaceID, taskID, id int) (domain.TaskMedia, []byte, error) {
	if !s.HasMedia() {
		return domain.TaskMedia{}, nil, ErrMediaNotFound
	}
	m, data, err := s.media.MediaFile(ctx, workspaceID, taskID, id)
	if errors.Is(err, repository.ErrNotFound) || (err == nil && m.Kind == domain.MediaLink) {
		return domain.TaskMedia{}, nil, ErrMediaNotFound
	}
	return m, data, err
}

// RemoveMedia deletes a photo, video or link from a task.
func (s *TaskService) RemoveMedia(ctx context.Context, workspaceID, taskID, id int) error {
	if !s.HasMedia() {
		return ErrMediaNotFound
	}
	err := s.media.DeleteMedia(ctx, workspaceID, taskID, id)
	if errors.Is(err, repository.ErrNotFound) {
		return ErrMediaNotFound
	}
	return err
}
