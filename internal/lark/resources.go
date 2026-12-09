package lark

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

const (
	maxResourcesPerMessage = 10
	// MaxResourceBytes is this bridge's own cap on one attachment; Feishu's is well above it.
	MaxResourceBytes = 20 * 1024 * 1024
)

// ResourceRef is an image or file a message carries, as Feishu reports it.
type ResourceRef struct {
	Type     string  `json:"type"`
	FileKey  string  `json:"fileKey"`
	FileName *string `json:"fileName,omitempty"`
}

// FetchedResource is a downloaded attachment: where it is, and which ref it came from.
type FetchedResource struct {
	Path     string  `json:"path"`
	Kind     string  `json:"kind"`
	FileKey  string  `json:"fileKey"`
	FileName *string `json:"fileName,omitempty"`
}

// Fetcher downloads a message's resources to local files so the agent can open them with its read tool.
type Fetcher struct {
	rest    *Rest
	dir     string
	onError func(message string)
}

func NewFetcher(rest *Rest, dir string, onError func(string)) *Fetcher {
	return &Fetcher{rest: rest, dir: dir, onError: onError}
}

func (f *Fetcher) Fetch(ctx context.Context, messageID string, refs []ResourceRef) []FetchedResource {
	var out []FetchedResource
	if len(refs) > maxResourcesPerMessage {
		f.onError(fmt.Sprintf("一条消息带了 %d 个附件，只取前 %d 个", len(refs), maxResourcesPerMessage))
	}
	for i, ref := range refs[:min(maxResourcesPerMessage, len(refs))] {
		path, err := f.download(ctx, messageID, ref, i+1)
		if err != nil {
			f.onError(err.Error())
			continue
		}
		out = append(out, FetchedResource{Path: path, Kind: ref.Type, FileKey: ref.FileKey, FileName: ref.FileName})
	}
	return out
}

// download writes a body to disk as it arrives, under a temporary name it takes for good once it is complete
// and within the cap; the file is owner-only from its first byte.
func (f *Fetcher) download(ctx context.Context, messageID string, ref ResourceRef, index int) (string, error) {
	res, err := f.rest.Get(ctx, fmt.Sprintf("/open-apis/im/v1/messages/%s/resources/%s?type=%s", url.PathEscape(messageID), url.PathEscape(ref.FileKey), ref.Type), RestUploadMS)
	if err != nil {
		return "", err
	}
	defer res.Body.Close()
	contentType := res.Header.Get("content-type")
	if res.StatusCode != http.StatusOK || strings.HasPrefix(contentType, "application/json") {
		text, _ := io.ReadAll(io.LimitReader(res.Body, 4096))
		return "", fmt.Errorf("下载 %s %s 失败：%d %s", ref.Type, ref.FileKey, res.StatusCode, string(text[:min(200, len(text))]))
	}
	if declared := res.ContentLength; declared > MaxResourceBytes {
		return "", fmt.Errorf("%s 太大（%d 字节），跳过", ref.FileKey, declared)
	}
	if err := os.MkdirAll(f.dir, 0o700); err != nil {
		return "", err
	}
	path := filepath.Join(f.dir, InboxFileName(messageID, index, ref, contentType))
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, nil, 0o600); err != nil {
		return "", err
	}
	written, err := func() (int64, error) {
		h, err := os.OpenFile(tmp, os.O_WRONLY|os.O_TRUNC, 0o600)
		if err != nil {
			return 0, err
		}
		defer h.Close()
		return io.Copy(h, io.LimitReader(res.Body, MaxResourceBytes+1))
	}()
	over := written > MaxResourceBytes
	if err == nil && !over {
		err = res.Body.Close()
	}
	if err != nil || over {
		os.Remove(tmp)
		if over {
			return "", fmt.Errorf("%s 超过 %d 字节，跳过", ref.FileKey, MaxResourceBytes)
		}
		return "", err
	}
	if err := os.Rename(tmp, path); err != nil {
		os.Remove(tmp)
		return "", err
	}
	return path, nil
}

var extByType = map[string]string{
	"image/png":       "png",
	"image/jpeg":      "jpg",
	"image/gif":       "gif",
	"image/webp":      "webp",
	"application/pdf": "pdf",
	"text/plain":      "txt",
}

var (
	unsafeID   = regexp.MustCompile(`[^A-Za-z0-9_-]+`)
	unsafeExt  = regexp.MustCompile(`[^A-Za-z0-9]`)
	unsafeStem = regexp.MustCompile(`[^A-Za-z0-9._-]+`)
	dotExt     = regexp.MustCompile(`\.[^.]*$`)
)

// InboxFileName: `{messageId}-{index}-{stem}.{ext}`, every part reduced to letters, digits, `_ . -`: the path
// ends up typed into a terminal. Ids are Feishu's, but the name must not depend on Feishu keeping them tame.
func InboxFileName(messageID string, index int, ref ResourceRef, contentType string) string {
	id := unsafeID.ReplaceAllString(messageID, "_")
	if len(id) > 64 {
		id = id[:64]
	}
	if id == "" {
		id = "msg"
	}
	mediaType := strings.ToLower(strings.TrimSpace(strings.Split(contentType, ";")[0]))
	ext := extByType[mediaType]
	if ext == "" {
		ext = "bin"
		if ref.FileName != nil {
			if parts := strings.Split(*ref.FileName, "."); len(parts) > 0 && parts[len(parts)-1] != "" {
				ext = parts[len(parts)-1]
			}
		}
	}
	ext = unsafeExt.ReplaceAllString(ext, "")
	if len(ext) > 10 {
		ext = ext[:10]
	}
	if ext == "" {
		ext = "bin"
	}
	stem := ref.FileKey
	if ref.FileName != nil {
		if s := dotExt.ReplaceAllString(*ref.FileName, ""); s != "" {
			stem = s
		}
	}
	stem = unsafeStem.ReplaceAllString(stem, "_")
	if len(stem) > 60 {
		stem = stem[:60]
	}
	return fmt.Sprintf("%s-%d-%s.%s", id, index, stem, ext)
}
