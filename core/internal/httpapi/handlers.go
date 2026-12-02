package httpapi

import (
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"strconv"
	"time"

	"github.com/google/uuid"

	"github.com/mikekomari/karina/core/internal/app"
	"github.com/mikekomari/karina/core/internal/domain"
)

var b64 = base64.StdEncoding

func badRequest(field, msg string) *app.Error {
	return &app.Error{Status: 400, Code: app.CodeValidation, Detail: "request failed schema validation",
		Fields: []domain.FieldError{{Field: field, Message: msg}}}
}

func (s *Server) previewMandate(w http.ResponseWriter, r *http.Request) {
	var d app.DraftView
	if _, e := readBody(r, &d); e != nil {
		s.problem(w, r, e)
		return
	}
	v, err := s.Svc.PreviewMandate(r.Context(), d)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	writeJSON(w, 200, v)
}

type issueReq struct {
	Draft              *app.DraftView `json:"draft"`
	RenderedTextSHA256 string         `json:"rendered_text_sha256"`
	ConfirmedAt        *time.Time     `json:"confirmed_at"`
}

func (s *Server) issueMandate(w http.ResponseWriter, r *http.Request) {
	key, e := idemKey(r)
	if e != nil {
		s.problem(w, r, e)
		return
	}
	var in issueReq
	raw, e := readBody(r, &in)
	if e != nil {
		s.problem(w, r, e)
		return
	}
	if in.Draft == nil || in.ConfirmedAt == nil {
		s.problem(w, r, badRequest("draft", "draft and confirmed_at are required"))
		return
	}
	if b, err := hex.DecodeString(in.RenderedTextSHA256); err != nil || len(b) != 32 {
		s.problem(w, r, badRequest("rendered_text_sha256", "must be 64 lowercase hex chars"))
		return
	}
	res, err := s.Svc.IssueMandate(r.Context(), app.IssueInput{Draft: *in.Draft, RenderedTextSHA256: in.RenderedTextSHA256,
		IdempotencyKey: key, CorrelationID: corr(r), BodyHash: app.BodyHash(raw)})
	if err != nil {
		s.fail(w, r, err)
		return
	}
	if res.Status == 201 {
		var mv struct {
			ID string `json:"id"`
		}
		_ = json.Unmarshal(res.Body, &mv)
		w.Header().Set("Location", "/v1/mandates/"+mv.ID)
	}
	writeRaw(w, res.Status, res.Body)
}

func (s *Server) listMandates(w http.ResponseWriter, r *http.Request) {
	pid, err := uuid.Parse(r.URL.Query().Get("principal_id"))
	if err != nil {
		s.problem(w, r, badRequest("principal_id", "required uuid"))
		return
	}
	limit, e := intParam(r, "limit", 50, 1, 200)
	if e != nil {
		s.problem(w, r, e)
		return
	}
	status := domain.Status(r.URL.Query().Get("status"))
	if status != "" && status != domain.StatusActive && status != domain.StatusExhausted && status != domain.StatusExpired && status != domain.StatusRevoked {
		s.problem(w, r, badRequest("status", "unknown status"))
		return
	}
	items, err := s.Svc.ListMandates(r.Context(), pid, status, limit)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	writeJSON(w, 200, map[string]any{"items": items, "next_cursor": nil})
}

func (s *Server) getMandate(w http.ResponseWriter, r *http.Request) {
	id, e := pathUUID(r, "mandate_id")
	if e != nil {
		s.problem(w, r, e)
		return
	}
	v, err := s.Svc.GetMandate(r.Context(), id)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	writeJSON(w, 200, v)
}

func (s *Server) revokeMandate(w http.ResponseWriter, r *http.Request) {
	id, e := pathUUID(r, "mandate_id")
	if e != nil {
		s.problem(w, r, e)
		return
	}
	key, e := idemKey(r)
	if e != nil {
		s.problem(w, r, e)
		return
	}
	var in struct {
		Reason string `json:"reason"`
	}
	raw, e := readBody(r, &in)
	if e != nil {
		s.problem(w, r, e)
		return
	}
	if in.Reason == "" || len(in.Reason) > 280 {
		s.problem(w, r, badRequest("reason", "1-280 characters required"))
		return
	}
	res, err := s.Svc.RevokeMandate(r.Context(), app.RevokeInput{MandateID: id, Reason: in.Reason, IdempotencyKey: key,
		CorrelationID: corr(r), BodyHash: app.BodyHash(raw)})
	if err != nil {
		s.fail(w, r, err)
		return
	}
	writeRaw(w, res.Status, res.Body)
}

type authReq struct {
	MandateID       uuid.UUID       `json:"mandate_id"`
	AgentID         uuid.UUID       `json:"agent_id"`
	MerchantID      uuid.UUID       `json:"merchant_id"`
	Category        domain.Category `json:"category"`
	AmountIDR       int64           `json:"amount_idr"`
	Currency        string          `json:"currency"`
	CatalogItemID   *uuid.UUID      `json:"catalog_item_id"`
	ItemDescription string          `json:"item_description"`
	RequestNonce    string          `json:"request_nonce"`
	AgentKeyID      string          `json:"agent_key_id"`
	DeliveryAddress string          `json:"delivery_address"`
	AgentSignature  string          `json:"agent_signature"`
}

func (s *Server) authorize(w http.ResponseWriter, r *http.Request) {
	key, e := idemKey(r)
	if e != nil {
		s.problem(w, r, e)
		return
	}
	var in authReq
	raw, e := readBody(r, &in)
	if e != nil {
		s.problem(w, r, e)
		return
	}
	nonce, err1 := b64.DecodeString(in.RequestNonce)
	sig, err2 := b64.DecodeString(in.AgentSignature)
	switch {
	case in.MandateID == uuid.Nil || in.AgentID == uuid.Nil || in.MerchantID == uuid.Nil:
		e = badRequest("mandate_id", "mandate_id, agent_id and merchant_id are required uuids")
	case !domain.ValidCategory(in.Category):
		e = badRequest("category", "unknown category")
	case in.AmountIDR < 1:
		e = badRequest("amount_idr", "must be >= 1")
	case in.Currency != "IDR":
		e = badRequest("currency", "must be IDR")
	case err1 != nil || len(nonce) < 16 || len(nonce) > 32:
		e = badRequest("request_nonce", "base64 of 16-32 bytes required")
	case err2 != nil || len(sig) == 0:
		e = badRequest("agent_signature", "base64 signature required")
	case in.AgentKeyID == "" || len(in.AgentKeyID) > 64:
		e = badRequest("agent_key_id", "required")
	case len(in.DeliveryAddress) > 300:
		e = badRequest("delivery_address", "max 300 characters")
	case len(in.ItemDescription) > 200:
		e = badRequest("item_description", "max 200 characters")
	}
	if e != nil {
		s.problem(w, r, e)
		return
	}
	req := domain.AuthRequest{MandateID: in.MandateID, AgentID: in.AgentID, MerchantID: in.MerchantID, Category: in.Category,
		AmountIDR: in.AmountIDR, Currency: in.Currency, RequestNonce: nonce, AgentKeyID: in.AgentKeyID, AgentSignature: sig,
		DeliveryAddress: in.DeliveryAddress}
	if in.CatalogItemID != nil {
		req.CatalogItemID = *in.CatalogItemID
	}
	res, err := s.Svc.Authorize(r.Context(), app.AuthorizeInput{Request: req, ItemDescription: in.ItemDescription,
		IdempotencyKey: key, CorrelationID: corr(r), BodyHash: app.BodyHash(raw)})
	if err != nil {
		s.fail(w, r, err)
		return
	}
	writeRaw(w, res.Status, res.Body)
}

func (s *Server) getAuthorization(w http.ResponseWriter, r *http.Request) {
	id, e := pathUUID(r, "authorization_id")
	if e != nil {
		s.problem(w, r, e)
		return
	}
	body, st, err := s.Svc.GetAuthorization(r.Context(), id)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	var m map[string]any
	if err := json.Unmarshal(body, &m); err != nil {
		s.fail(w, r, err)
		return
	}
	m["settlement"] = st
	writeJSON(w, 200, m)
}

type settlementReq struct {
	RailRef       string `json:"rail_ref"`
	Status        string `json:"status"`
	AmountIDR     int64  `json:"amount_idr"`
	NMID          string `json:"merchant_qris_nmid"`
	Simulated     *bool  `json:"simulated"`
	RailSignature string `json:"rail_signature"`
}

func (s *Server) reportSettlement(w http.ResponseWriter, r *http.Request) {
	id, e := pathUUID(r, "authorization_id")
	if e != nil {
		s.problem(w, r, e)
		return
	}
	key, e := idemKey(r)
	if e != nil {
		s.problem(w, r, e)
		return
	}
	var in settlementReq
	raw, e := readBody(r, &in)
	if e != nil {
		s.problem(w, r, e)
		return
	}
	sig, err := b64.DecodeString(in.RailSignature)
	if in.RailRef == "" || len(in.RailRef) > 64 || in.Simulated == nil || in.NMID == "" || err != nil {
		s.problem(w, r, badRequest("rail_ref", "rail_ref, status, amount_idr, merchant_qris_nmid, simulated, rail_signature are required"))
		return
	}
	res, err := s.Svc.ReportSettlement(r.Context(), app.SettlementInput{AuthorizationID: id, RailRef: in.RailRef,
		Status: in.Status, AmountIDR: in.AmountIDR, NMID: in.NMID, Simulated: *in.Simulated, RailSignature: sig,
		IdempotencyKey: key, CorrelationID: corr(r), BodyHash: app.BodyHash(raw)})
	if err != nil {
		s.fail(w, r, err)
		return
	}
	writeRaw(w, res.Status, res.Body)
}

type injectionReq struct {
	MandateID     *uuid.UUID `json:"mandate_id"`
	SourceKind    string     `json:"source_kind"`
	SourceRef     string     `json:"source_ref"`
	PatternIDs    []string   `json:"pattern_ids"`
	Excerpt       string     `json:"excerpt"`
	ExcerptSHA256 string     `json:"excerpt_sha256"`
	FixtureID     *string    `json:"fixture_id"`
}

func (s *Server) reportInjection(w http.ResponseWriter, r *http.Request) {
	key, e := idemKey(r)
	if e != nil {
		s.problem(w, r, e)
		return
	}
	var in injectionReq
	raw, e := readBody(r, &in)
	if e != nil {
		s.problem(w, r, e)
		return
	}
	h, err := hex.DecodeString(in.ExcerptSHA256)
	switch {
	case in.SourceKind != "review" && in.SourceKind != "item_description" && in.SourceKind != "search_result" && in.SourceKind != "other":
		e = badRequest("source_kind", "unknown source_kind")
	case len(in.PatternIDs) == 0:
		e = badRequest("pattern_ids", "at least one pattern id")
	case err != nil || len(h) != 32:
		e = badRequest("excerpt_sha256", "64 hex chars")
	case len(in.Excerpt) > 500 || len(in.SourceRef) > 128:
		e = badRequest("excerpt", "excerpt max 500, source_ref max 128")
	}
	if e != nil {
		s.problem(w, r, e)
		return
	}
	row := app.InjectionRow{CorrelationID: corr(r), MandateID: in.MandateID, SourceKind: in.SourceKind, SourceRef: in.SourceRef,
		PatternIDs: in.PatternIDs, ExcerptSHA256: h, Excerpt: in.Excerpt}
	if in.FixtureID != nil {
		row.FixtureID = *in.FixtureID
	}
	res, err := s.Svc.ReportInjection(r.Context(), app.InjectionInput{Row: row, IdempotencyKey: key, BodyHash: app.BodyHash(raw)})
	if err != nil {
		s.fail(w, r, err)
		return
	}
	writeRaw(w, res.Status, res.Body)
}

func intParam(r *http.Request, name string, def, lo, hi int64) (int, *app.Error) {
	v := r.URL.Query().Get(name)
	if v == "" {
		return int(def), nil
	}
	n, err := strconv.ParseInt(v, 10, 64)
	if err != nil || n < lo || n > hi {
		return 0, badRequest(name, "out of range")
	}
	return int(n), nil
}

func int64Param(r *http.Request, name string, def, lo int64) (int64, *app.Error) {
	v := r.URL.Query().Get(name)
	if v == "" {
		return def, nil
	}
	n, err := strconv.ParseInt(v, 10, 64)
	if err != nil || n < lo {
		return 0, badRequest(name, "out of range")
	}
	return n, nil
}

var eventTypes = map[string]bool{"MANDATE_ISSUED": true, "MANDATE_REVOKED": true, "AUTHORIZATION_DECIDED": true,
	"SETTLEMENT_REPORTED": true, "INJECTION_FLAGGED": true}

func (s *Server) listAudit(w http.ResponseWriter, r *http.Request) {
	after, e := int64Param(r, "after_seq", 0, 0)
	if e != nil {
		s.problem(w, r, e)
		return
	}
	limit, e := intParam(r, "limit", 50, 1, 200)
	if e != nil {
		s.problem(w, r, e)
		return
	}
	et := r.URL.Query().Get("event_type")
	if et != "" && !eventTypes[et] {
		s.problem(w, r, badRequest("event_type", "unknown event type"))
		return
	}
	cid := r.URL.Query().Get("correlation_id")
	if len(cid) > 128 {
		s.problem(w, r, badRequest("correlation_id", "too long"))
		return
	}
	page, err := s.Svc.ListAudit(r.Context(), after, limit, et, cid)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	writeJSON(w, 200, page)
}

func (s *Server) verifyAudit(w http.ResponseWriter, r *http.Request) {
	from, e := int64Param(r, "from_seq", 1, 1)
	if e != nil {
		s.problem(w, r, e)
		return
	}
	to, e := int64Param(r, "to_seq", 0, 1)
	if e != nil {
		s.problem(w, r, e)
		return
	}
	v, err := s.Svc.VerifyAudit(r.Context(), from, to)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	writeJSON(w, 200, v)
}

func (s *Server) listKeys(w http.ResponseWriter, r *http.Request) {
	keys, err := s.Keys(r.Context())
	if err != nil {
		s.fail(w, r, err)
		return
	}
	w.Header().Set("Cache-Control", "max-age=300")
	writeJSON(w, 200, map[string]any{"keys": keys})
}

func (s *Server) health(w http.ResponseWriter, r *http.Request) {
	skew, dbOK := s.Svc.CheckClock(r.Context())
	body := map[string]any{"status": "ok", "db": "ok", "clock_skew_ms": skew.Milliseconds()}
	status := 200
	if !dbOK {
		body["db"], body["status"], status = "down", "degraded", 503
	} else if !s.Svc.Ready() {
		body["status"], status = "degraded", 503
	}
	writeJSON(w, status, body)
}
