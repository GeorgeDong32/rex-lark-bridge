package lark

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"mime/multipart"
	"net/textproto"
	"os"
	"path/filepath"
	"strings"
)

// `rex-lark reply --file`: upload a local file through the REST adapter and post it as an image / file message.
type UploadMeta struct {
	Kind string `json:"kind"`
	// Feishu's `file_type` for the file endpoint.
	FileType string `json:"fileType,omitempty"`
	Name     string `json:"name"`
}

var imageExts = map[string]bool{"png": true, "jpg": true, "jpeg": true, "gif": true, "webp": true, "bmp": true}

var fileTypes = map[string]string{"opus": "opus", "mp4": "mp4", "pdf": "pdf", "doc": "doc", "docx": "doc", "xls": "xls", "xlsx": "xls", "ppt": "ppt", "pptx": "ppt"}

// Feishu's hard limits.
const (
	MaxImageBytes = 10 * 1024 * 1024
	MaxFileBytes  = 30 * 1024 * 1024
)

// extname is Node's: a dot at the start of the name is part of the name, not an extension.
func extname(path string) string {
	base := filepath.Base(path)
	i := strings.LastIndex(base, ".")
	if i <= 0 {
		return ""
	}
	return base[i:]
}

// ClassifyUpload says what a path will be sent as; it refuses what cannot be sent with a readable reason.
func ClassifyUpload(path string, size int64) (UploadMeta, error) {
	if !filepath.IsAbs(path) {
		return UploadMeta{}, errors.New("路径必须是绝对路径")
	}
	st, err := os.Stat(path)
	if err != nil || !st.Mode().IsRegular() {
		return UploadMeta{}, errors.New("文件不存在")
	}
	if size < 0 {
		size = st.Size()
	}
	ext := strings.ToLower(strings.TrimPrefix(extname(path), "."))
	name := filepath.Base(path)
	if imageExts[ext] {
		if size > MaxImageBytes {
			return UploadMeta{}, fmt.Errorf("%s 超过 10 MiB（图片上限）", name)
		}
		return UploadMeta{Kind: "image", Name: name}, nil
	}
	if size > MaxFileBytes {
		return UploadMeta{}, fmt.Errorf("%s 超过 30 MiB（文件上限）", name)
	}
	fileType := fileTypes[ext]
	if fileType == "" {
		fileType = "stream"
	}
	return UploadMeta{Kind: "file", FileType: fileType, Name: name}, nil
}

// Uploader uploads through the REST adapter and posts the result to a chat.
type Uploader struct {
	rest *Rest
}

func NewUploader(rest *Rest) *Uploader { return &Uploader{rest: rest} }

// contentType is what the Bun version's `Bun.file(path).type` said for the part: the system's type for the
// extension, with no space after the semicolon, and octet-stream for an extension nobody knows.
func contentType(name string) string {
	t := mime.TypeByExtension(strings.ToLower(extname(name)))
	t = strings.ReplaceAll(t, "; charset=", ";charset=")
	if t == "" {
		return "application/octet-stream"
	}
	return t
}

func (u *Uploader) upload(ctx context.Context, path string, meta UploadMeta) (string, error) {
	res, err := u.rest.PostForm(ctx, "/open-apis/im/v1/"+meta.Kind+"s", func() (write func(*multipart.Writer) error, release func(), err error) {
		// Opened per attempt, before any request: a token Feishu rejects means the body is built again from
		// the file's start, and a file that will not open never reaches Feishu.
		f, err := os.Open(path)
		if err != nil {
			return nil, nil, err
		}
		write = func(w *multipart.Writer) error {
			if meta.Kind != "image" {
				if err := w.WriteField("file_type", meta.FileType); err != nil {
					return err
				}
				if err := w.WriteField("file_name", meta.Name); err != nil {
					return err
				}
			} else if err := w.WriteField("image_type", "message"); err != nil {
				return err
			}
			h := textproto.MIMEHeader{}
			h.Set("Content-Disposition", fmt.Sprintf(`form-data; name=%q; filename=%q`, meta.Kind, meta.Name))
			h.Set("Content-Type", contentType(meta.Name))
			part, err := w.CreatePart(h)
			if err != nil {
				return err
			}
			_, err = io.Copy(part, f)
			return err
		}
		return write, func() { f.Close() }, nil
	})
	if err != nil {
		return "", err
	}
	defer res.Body.Close()
	var body struct {
		Code *int64            `json:"code"`
		Msg  string            `json:"msg"`
		Data map[string]string `json:"data"`
	}
	if err := json.NewDecoder(res.Body).Decode(&body); err != nil && !errors.Is(err, io.EOF) {
		return "", err
	}
	key := ""
	if body.Data != nil {
		if meta.Kind == "image" {
			key = body.Data["image_key"]
		} else {
			key = body.Data["file_key"]
		}
	}
	if key == "" {
		return "", errors.New(strings.TrimSpace(fmt.Sprintf("上传 %s 失败：%s %s", meta.Name, codeOr(body.Code, ""), body.Msg)))
	}
	return key, nil
}

func codeOr(code *int64, def string) string {
	if code == nil {
		return def
	}
	return fmt.Sprint(*code)
}

// Send uploads `path` and posts it to the chat as an image / file message.
func (u *Uploader) Send(ctx context.Context, chatID, path string, meta *UploadMeta) (UploadMeta, error) {
	if meta == nil {
		m, err := ClassifyUpload(path, -1)
		if err != nil {
			return UploadMeta{}, err
		}
		meta = &m
	}
	key, err := u.upload(ctx, path, *meta)
	if err != nil {
		return UploadMeta{}, err
	}
	content := newObj2("image_key", key)
	if meta.Kind != "image" {
		content = newObj2("file_key", key)
	}
	res, err := u.rest.PostJSON(ctx, "/open-apis/im/v1/messages?receive_id_type=chat_id", newObj2("receive_id", chatID, "msg_type", meta.Kind, "content", Stringify(content)))
	if err != nil {
		return UploadMeta{}, err
	}
	defer res.Body.Close()
	var body struct {
		Code *int64 `json:"code"`
		Msg  string `json:"msg"`
	}
	if err := json.NewDecoder(res.Body).Decode(&body); err != nil && !errors.Is(err, io.EOF) {
		return UploadMeta{}, err
	}
	if body.Code == nil || *body.Code != 0 {
		return UploadMeta{}, errors.New(strings.TrimSpace(fmt.Sprintf("发送 %s 失败：%s %s", meta.Name, codeOr(body.Code, ""), body.Msg)))
	}
	return *meta, nil
}
