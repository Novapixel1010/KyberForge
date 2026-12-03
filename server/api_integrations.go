package server

import (
	"context"
	"net/http"
	"strings"

	"github.com/novapixel1010/kyberforge/internal/dashpush"
)

func (s *Server) routesIntegrations(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/v1/integrations/dashboard", s.handleGetDashPush)
	mux.HandleFunc("PUT /api/v1/integrations/dashboard", s.handlePutDashPush)
	mux.HandleFunc("POST /api/v1/integrations/dashboard/test", s.handleTestDashPush)
}

// dashPushView never returns the API key itself.
type dashPushView struct {
	Enabled         bool             `json:"enabled"`
	BaseURL         string           `json:"base_url"`
	IntervalSeconds int              `json:"interval_seconds"`
	HasAPIKey       bool             `json:"has_api_key"`
	APIKeyHint      string           `json:"api_key_hint,omitempty"`
	Endpoint        string           `json:"endpoint,omitempty"`
	Schema          string           `json:"schema"`
	Last            *dashpush.Result `json:"last,omitempty"`
}

func (s *Server) dashPushView(c dashpush.Config) dashPushView {
	v := dashPushView{Enabled: c.Enabled, BaseURL: c.BaseURL, IntervalSeconds: c.IntervalSeconds, HasAPIKey: c.APIKey != "", Schema: dashpush.Schema}
	if k := c.APIKey; len(k) > 4 {
		v.APIKeyHint = "…" + k[len(k)-4:]
	}
	if ep, err := dashpush.Endpoint(c.BaseURL); err == nil {
		v.Endpoint = ep
	}
	if s.DashPush != nil {
		v.Last = s.DashPush.Last()
	}
	return v
}

// dashPushInput is the form body. APIKey nil = keep the stored key, "" = clear it.
type dashPushInput struct {
	Enabled         bool    `json:"enabled"`
	BaseURL         string  `json:"base_url"`
	APIKey          *string `json:"api_key"`
	IntervalSeconds int     `json:"interval_seconds"`
}

func (s *Server) mergeDashPush(ctx context.Context, in dashPushInput) (dashpush.Config, error) {
	cur, err := dashpush.LoadConfig(ctx, s.Store)
	if err != nil {
		return cur, err
	}
	c := dashpush.Config{Enabled: in.Enabled, BaseURL: in.BaseURL, APIKey: cur.APIKey, IntervalSeconds: in.IntervalSeconds}
	if in.APIKey != nil {
		c.APIKey = strings.TrimSpace(*in.APIKey)
	}
	c.Normalize()
	return c, nil
}

func (s *Server) handleGetDashPush(w http.ResponseWriter, r *http.Request) {
	c, err := dashpush.LoadConfig(r.Context(), s.Store)
	if err != nil {
		s.writeStoreError(w, err)
		return
	}
	writeJSON(w, 200, s.dashPushView(c))
}

func (s *Server) handlePutDashPush(w http.ResponseWriter, r *http.Request) {
	var in dashPushInput
	if err := readJSON(r, &in); err != nil {
		writeError(w, 400, err.Error())
		return
	}
	c, err := s.mergeDashPush(r.Context(), in)
	if err != nil {
		s.writeStoreError(w, err)
		return
	}
	if c.Enabled || c.BaseURL != "" {
		if _, err := dashpush.Endpoint(c.BaseURL); err != nil {
			writeErrorCode(w, 400, "invalid_base_url", err.Error())
			return
		}
	}
	if err := s.Store.SetJSON(r.Context(), dashpush.SettingsKey, c); err != nil {
		s.writeStoreError(w, err)
		return
	}
	s.Log.Info("external dashboard push updated", "enabled", c.Enabled, "base_url", c.BaseURL, "has_api_key", c.APIKey != "", "interval", c.IntervalSeconds)
	if s.DashPush != nil {
		s.DashPush.Notify()
	}
	s.Hub.Notify()
	writeJSON(w, 200, s.dashPushView(c))
}

// handleTestDashPush sends one snapshot with reason "test" using the posted
// (possibly unsaved) settings and reports exactly what happened.
func (s *Server) handleTestDashPush(w http.ResponseWriter, r *http.Request) {
	var in dashPushInput
	if err := readJSON(r, &in); err != nil {
		writeError(w, 400, err.Error())
		return
	}
	c, err := s.mergeDashPush(r.Context(), in)
	if err != nil {
		s.writeStoreError(w, err)
		return
	}
	res := s.DashPush.Push(r.Context(), c, "test")
	s.Log.Info("dashboard test push", "url", res.URL, "ok", res.OK, "status", res.StatusCode, "err", res.Error)
	writeJSON(w, 200, res)
}
