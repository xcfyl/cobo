package app

import (
	"encoding/base64"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"syscall"

	"github.com/xcfyl/cobo/internal/agent"
)

const (
	maxAttachmentsPerMessage = 4
	maxImageAttachmentBytes  = 5 << 20 // 5 MiB
)

type AttachmentInput struct {
	Path     string `json:"path,omitempty"`
	MimeType string `json:"mimeType,omitempty"`
	Data     string `json:"data,omitempty"`
}

func allowedImageMime(mime string) bool {
	switch strings.ToLower(strings.TrimSpace(mime)) {
	case "image/png", "image/jpeg", "image/webp", "image/gif":
		return true
	}
	return false
}

func mimeFromExt(path string) string {
	switch strings.ToLower(filepath.Ext(path)) {
	case ".png":
		return "image/png"
	case ".jpg", ".jpeg":
		return "image/jpeg"
	case ".webp":
		return "image/webp"
	case ".gif":
		return "image/gif"
	}
	return ""
}

func resolveAttachments(workspaceDir string, inputs []AttachmentInput) ([]agent.Attachment, error) {
	if len(inputs) == 0 {
		return nil, nil
	}
	if len(inputs) > maxAttachmentsPerMessage {
		return nil, InputError(fmt.Sprintf("attach at most %d images per message", maxAttachmentsPerMessage))
	}
	out := make([]agent.Attachment, 0, len(inputs))
	for _, in := range inputs {
		label := strings.TrimSpace(in.Path)
		var raw []byte
		if in.Data != "" {
			decoded, err := base64.StdEncoding.DecodeString(strings.TrimSpace(in.Data))
			if err != nil {
				return nil, InputError("invalid base64 image attachment")
			}
			if len(decoded) == 0 || len(decoded) > maxImageAttachmentBytes {
				return nil, InputError("image attachment must be between 1 byte and 5 MiB")
			}
			raw = decoded
		} else {
			if label == "" {
				return nil, InputError("attachment requires a file path or base64 data")
			}
			target := label
			if strings.HasPrefix(target, "~/") {
				if home, err := os.UserHomeDir(); err == nil {
					target = filepath.Join(home, strings.TrimPrefix(target, "~/"))
				}
			} else if !filepath.IsAbs(target) {
				target = filepath.Join(workspaceDir, target)
			}
			f, err := os.OpenFile(target, os.O_RDONLY|syscall.O_NONBLOCK, 0)
			if err != nil {
				return nil, InputError(fmt.Sprintf("cannot read attachment %s: %v", label, err))
			}
			info, statErr := f.Stat()
			if statErr != nil || !info.Mode().IsRegular() {
				_ = f.Close()
				return nil, InputError(fmt.Sprintf("attachment %s is not a regular file", label))
			}
			if info.Size() == 0 || info.Size() > maxImageAttachmentBytes {
				_ = f.Close()
				return nil, InputError(fmt.Sprintf("attachment %s exceeds 5 MiB limit", label))
			}
			data, readErr := io.ReadAll(io.LimitReader(f, maxImageAttachmentBytes+1))
			_ = f.Close()
			if readErr != nil {
				return nil, InputError(fmt.Sprintf("cannot read attachment %s: %v", label, readErr))
			}
			if len(data) == 0 || len(data) > maxImageAttachmentBytes {
				return nil, InputError(fmt.Sprintf("attachment %s exceeds 5 MiB limit", label))
			}
			raw = data
		}

		detected := http.DetectContentType(raw)
		mime := strings.ToLower(strings.TrimSpace(in.MimeType))
		if !allowedImageMime(mime) {
			if allowedImageMime(detected) {
				mime = detected
			} else if byExt := mimeFromExt(label); allowedImageMime(byExt) {
				mime = byExt
			}
		}
		if !allowedImageMime(mime) {
			return nil, InputError(fmt.Sprintf("unsupported image format %q (use PNG, JPEG, GIF, or WebP)", detected))
		}
		out = append(out, agent.Attachment{
			Kind:     "image",
			Path:     label,
			MimeType: mime,
			Data:     base64.StdEncoding.EncodeToString(raw),
		})
	}
	return out, nil
}
