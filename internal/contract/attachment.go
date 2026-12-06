package contract

import (
	"net/url"
	"strings"
)

type Attachment struct {
	Name      string `json:"name"`
	URL       string `json:"url"`
	SizeBytes *int64 `json:"size_bytes"`
}

func (a Attachment) Valid() bool {
	if strings.TrimSpace(a.Name) == "" || a.SizeBytes == nil || *a.SizeBytes < 0 {
		return false
	}
	u, err := url.Parse(a.URL)
	return err == nil && (u.Scheme == "https" || u.Scheme == "http") && u.Hostname() != "" && u.User == nil
}
