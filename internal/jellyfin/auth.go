package jellyfin

import (
	"context"
	"net/http"
	"regexp"
	"strings"

	"github.com/andreisugu/tektifin/internal/store"
)

type ctxKey int

const (
	ctxUserKey ctxKey = iota
	ctxSessionKey
	ctxClientMetaKey
)

// ClientMeta holds parsed fields from MediaBrowser Authorization header.
type ClientMeta struct {
	Client   string
	Device   string
	DeviceID string
	Version  string
	Token    string
}

var reAuthParam = regexp.MustCompile(`(?i)([a-zA-Z]+)\s*=\s*(?:"([^"]*)"|([^,\s]+))`)

// ParseMediaBrowserAuth extracts Client, Device, DeviceId, Version, Token from Jellyfin headers & query params.
func ParseMediaBrowserAuth(r *http.Request) ClientMeta {
	var cm ClientMeta
	for _, hdr := range []string{r.Header.Get("Authorization"), r.Header.Get("X-Emby-Authorization")} {
		if hdr == "" {
			continue
		}
		for _, m := range reAuthParam.FindAllStringSubmatch(hdr, -1) {
			k := strings.ToLower(m[1])
			v := m[2]
			if v == "" {
				v = m[3]
			}
			switch k {
			case "client":
				cm.Client = v
			case "device":
				cm.Device = v
			case "deviceid":
				cm.DeviceID = v
			case "version":
				cm.Version = v
			case "token":
				cm.Token = v
			}
		}
	}
	if cm.Token == "" {
		if t := r.Header.Get("X-Emby-Token"); t != "" {
			cm.Token = strings.TrimSpace(t)
		} else if t := r.Header.Get("X-MediaBrowser-Token"); t != "" {
			cm.Token = strings.TrimSpace(t)
		} else if t := r.URL.Query().Get("ApiKey"); t != "" {
			cm.Token = strings.TrimSpace(t)
		} else if t := r.URL.Query().Get("api_key"); t != "" {
			cm.Token = strings.TrimSpace(t)
		} else if t := r.URL.Query().Get("Token"); t != "" {
			cm.Token = strings.TrimSpace(t)
		} else if t := r.URL.Query().Get("token"); t != "" {
			cm.Token = strings.TrimSpace(t)
		}
	}
	return cm
}

func currentUser(r *http.Request) *store.User {
	if u, ok := r.Context().Value(ctxUserKey).(*store.User); ok {
		return u
	}
	return nil
}

func currentSession(r *http.Request) *store.Session {
	if s, ok := r.Context().Value(ctxSessionKey).(*store.Session); ok {
		return s
	}
	return nil
}

func withAuth(r *http.Request, u *store.User, sess *store.Session, cm ClientMeta) *http.Request {
	ctx := context.WithValue(r.Context(), ctxUserKey, u)
	ctx = context.WithValue(ctx, ctxSessionKey, sess)
	ctx = context.WithValue(ctx, ctxClientMetaKey, cm)
	return r.WithContext(ctx)
}
