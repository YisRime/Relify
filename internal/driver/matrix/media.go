package matrix

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"maunium.net/go/mautrix/appservice"
	"maunium.net/go/mautrix/id"
)

// uploadFromURL 下载远程文件并将其上传到媒体仓库。
func (m *Matrix) uploadFromURL(ctx context.Context, intent *appservice.IntentAPI, urlStr, mimeType string) (string, error) {
	if strings.HasPrefix(urlStr, "mxc://") {
		return urlStr, nil
	}

	downCtx, cancel := context.WithTimeout(ctx, 60*time.Second)
	defer cancel()

	req, err := http.NewRequestWithContext(downCtx, "GET", urlStr, nil)
	if err != nil {
		return "", err
	}

	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("File Download Failed: %d", resp.StatusCode)
	}

	data, err := io.ReadAll(resp.Body)
	if err != nil {
		return "", err
	}

	if mimeType == "" {
		mimeType = resp.Header.Get("Content-Type")
		if mimeType == "" {
			mimeType = "application/octet-stream"
		}
	}

	uploadResp, err := intent.UploadBytes(ctx, data, mimeType)
	if err != nil {
		slog.Error("[Matrix]Media Upload Failed", "err", err)
		return "", err
	}

	return string(uploadResp.ContentURI.CUString()), nil
}

// mxcToURL 将 mxc URI 转换为可下载的 HTTP URL。
func (m *Matrix) mxcToURL(mxc string) string {
	if strings.HasPrefix(mxc, "mxc://") {
		uri, err := id.ParseContentURI(mxc)
		if err != nil {
			return mxc
		}
		baseURL := strings.TrimRight(m.cfg.APIURL, "/")
		if m.cfg.ServerDomain != "" && m.cfg.ServerDomain != m.cfg.Domain {
			baseURL = m.cfg.ServerDomain
			if !strings.HasPrefix(baseURL, "http://") && !strings.HasPrefix(baseURL, "https://") {
				baseURL = "https://" + baseURL
			}
			baseURL = strings.TrimRight(baseURL, "/")
		}
		return fmt.Sprintf("%s/_matrix/media/v3/download/%s/%s", baseURL, uri.Homeserver, uri.FileID)
	}
	return mxc
}
