package web

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/scott/castbot/internal/notify"
	"github.com/scott/castbot/internal/store"
)

const pwaManifestJSON = `{
  "name": "castbot",
  "short_name": "castbot",
  "start_url": "/",
  "scope": "/",
  "display": "standalone",
  "background_color": "#0d1214",
  "theme_color": "#0d1214",
  "icons": [
    {
      "src": "/static/icon-192.png",
      "sizes": "192x192",
      "type": "image/png",
      "purpose": "any maskable"
    },
    {
      "src": "/static/icon-512.png",
      "sizes": "512x512",
      "type": "image/png",
      "purpose": "any maskable"
    },
    {
      "src": "/static/icon.svg",
      "sizes": "any",
      "type": "image/svg+xml",
      "purpose": "any"
    }
  ]
}
`

var (
	pwaManifestBytes = []byte(pwaManifestJSON)
	pwaManifestETag  = `"` + contentTag(pwaManifestBytes) + `"`
)

func (s *Server) serveManifest(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/manifest+json")
	w.Header().Set("Cache-Control", "public, max-age=3600")
	w.Header().Set("ETag", pwaManifestETag)
	http.ServeContent(w, r, "manifest.webmanifest", time.Time{}, bytes.NewReader(pwaManifestBytes))
}

func (s *Server) serveServiceWorker(w http.ResponseWriter, r *http.Request) {
	asset, ok := staticAssets["sw.js"]
	if !ok {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Content-Type", "application/javascript; charset=utf-8")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Service-Worker-Allowed", "/")
	w.Header().Set("ETag", `"`+asset.tag+`"`)
	http.ServeContent(w, r, "sw.js", time.Time{}, bytes.NewReader(asset.body))
}

func (s *Server) vapidKey(w http.ResponseWriter, r *http.Request) {
	_, _, ok := s.requireUser(w, r)
	if !ok {
		return
	}
	if s.webpush == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "webpush_unavailable"})
		return
	}
	pub, err := s.webpush.PublicKey(r.Context())
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "vapid_unavailable"})
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"publicKey": pub})
}

type pushSubscribeRequest struct {
	Endpoint string `json:"endpoint"`
	Keys     struct {
		P256DH string `json:"p256dh"`
		Auth   string `json:"auth"`
	} `json:"keys"`
	Label string `json:"label"`
}

func (s *Server) pushSubscribe(w http.ResponseWriter, r *http.Request) {
	user, _, ok := s.requireUser(w, r)
	if !ok {
		return
	}
	var req pushSubscribeRequest
	dec := json.NewDecoder(io.LimitReader(r.Body, 16384))
	if err := dec.Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid_json"})
		return
	}
	endpointURL, err := notify.ValidatePushEndpoint(req.Endpoint)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid_endpoint"})
		return
	}
	p256dh, authKey, err := notify.ValidatePushKeys(req.Keys.P256DH, req.Keys.Auth)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid_keys"})
		return
	}
	keysRaw, err := json.Marshal(struct {
		P256DH string `json:"p256dh"`
		Auth   string `json:"auth"`
	}{
		P256DH: p256dh,
		Auth:   authKey,
	})
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "encode_failed"})
		return
	}
	label := strings.TrimSpace(req.Label)
	if len(label) > 120 {
		label = label[:120]
	}
	sub, err := s.store.UpsertPushSubscription(r.Context(), user.ID, store.PushSubscriptionInput{
		Endpoint:  endpointURL.String(),
		KeysJSON:  string(keysRaw),
		Label:     label,
		UserAgent: userAgent(r),
	})
	if err != nil {
		if errors.Is(err, store.ErrInvalid) {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid_subscription"})
			return
		}
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "save_failed"})
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{
		"id":    sub.ID,
		"label": sub.Label,
	})
}

type pushUnsubscribeRequest struct {
	ID       string `json:"id"`
	Endpoint string `json:"endpoint"`
}

func (s *Server) pushUnsubscribe(w http.ResponseWriter, r *http.Request) {
	user, _, ok := s.requireUser(w, r)
	if !ok {
		return
	}
	var req pushUnsubscribeRequest
	dec := json.NewDecoder(io.LimitReader(r.Body, 16384))
	if err := dec.Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid_json"})
		return
	}
	id := strings.TrimSpace(req.ID)
	endpoint := strings.TrimSpace(req.Endpoint)
	if id == "" && endpoint == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "missing_target"})
		return
	}
	if id != "" {
		err := s.store.DeletePushSubscription(r.Context(), user.ID, id)
		if errors.Is(err, store.ErrNotFound) {
			writeJSON(w, http.StatusNotFound, map[string]string{"error": "not_found"})
			return
		}
		if err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "delete_failed"})
			return
		}
		writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
		return
	}
	err := s.store.DeletePushSubscriptionByEndpoint(r.Context(), user.ID, endpoint)
	if err != nil && !errors.Is(err, store.ErrNotFound) {
		if errors.Is(err, store.ErrInvalid) {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid_endpoint"})
			return
		}
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "delete_failed"})
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}
