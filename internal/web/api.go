package web

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"strconv"

	"github.com/million-chat/mc/internal/engine"
)

// The JSON API for accounts, the reel grid, workflows, the ledger and the
// queue view (design §9.1). Each
// handler decodes, calls the Service with the session's workspace and writes
// JSON; every error has the shape {"error": "<plain words>"}.

const maxAPIBody = 1 << 20

// registerAPI adds the routes; AdminHandler calls it.
func (s *server) registerAPI(mux *http.ServeMux) {
	mux.Handle("GET /api/accounts", s.api(http.HandlerFunc(s.listAccounts)))
	mux.Handle("GET /api/accounts/{id}/reels", s.api(http.HandlerFunc(s.listReels)))
	mux.Handle("POST /api/workflows", s.api(http.HandlerFunc(s.createWorkflow)))
	mux.Handle("GET /api/workflows/{id}", s.api(http.HandlerFunc(s.getWorkflow)))
	mux.Handle("PUT /api/workflows/{id}", s.api(http.HandlerFunc(s.updateWorkflow)))
	mux.Handle("POST /api/workflows/{id}/publish", s.api(http.HandlerFunc(s.publishWorkflow)))
	mux.Handle("POST /api/workflows/{id}/pause", s.api(s.changeHandler((*Service).PauseWorkflow)))
	mux.Handle("POST /api/workflows/{id}/resume", s.api(s.changeHandler((*Service).ResumeWorkflow)))
	mux.Handle("POST /api/workflows/{id}/unpublish", s.api(s.changeHandler((*Service).UnpublishWorkflow)))
	mux.Handle("GET /api/runs", s.api(http.HandlerFunc(s.listRuns)))
	mux.Handle("POST /api/runs/{id}/replay", s.api(http.HandlerFunc(s.replayRun)))
	mux.Handle("DELETE /api/runs/{id}", s.api(http.HandlerFunc(s.resetRun)))
	mux.Handle("GET /api/comments", s.api(http.HandlerFunc(s.listComments)))
	mux.Handle("GET /api/queues", s.api(http.HandlerFunc(s.listQueues)))
}

// pathID reads the {id} segment; a non-number is a 404 like any unknown id.
func pathID(w http.ResponseWriter, r *http.Request) (int64, bool) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		writeError(w, http.StatusNotFound, "not found")
		return 0, false
	}
	return id, true
}

// readJSON decodes the request body into v, or answers 400.
func readJSON(w http.ResponseWriter, r *http.Request, v any) bool {
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxAPIBody)).Decode(v); err != nil {
		writeError(w, http.StatusBadRequest, "the request body must be valid JSON")
		return false
	}
	return true
}

// writeServiceError maps a Service error to its status and body.
func writeServiceError(w http.ResponseWriter, what string, err error) {
	var bad BadInputError
	var invalid ValidationError
	switch {
	case errors.Is(err, ErrNotFound):
		writeError(w, http.StatusNotFound, "not found")
	case errors.As(err, &bad):
		writeError(w, http.StatusBadRequest, bad.Msg)
	case errors.Is(err, ErrDuplicateReel), errors.Is(err, ErrNeedsPublish),
		errors.Is(err, engine.ErrNotReplayable), errors.Is(err, engine.ErrCallInProgress):
		writeError(w, http.StatusConflict, err.Error())
	case errors.As(err, &invalid):
		writeJSON(w, http.StatusUnprocessableEntity, map[string]any{"errors": invalid.Problems})
	case errors.Is(err, ErrMetaUnavailable):
		writeError(w, http.StatusBadGateway, "Instagram didn't answer; try again in a moment")
	default:
		slog.Error("web: "+what, "err", err)
		writeError(w, http.StatusInternalServerError, "internal error")
	}
}

func (s *server) listAccounts(w http.ResponseWriter, r *http.Request) {
	sess, _ := FromContext(r.Context())
	accounts, err := s.svc.ListAccounts(r.Context(), sess.WorkspaceID)
	if err != nil {
		writeServiceError(w, "list accounts", err)
		return
	}
	writeJSON(w, http.StatusOK, accounts)
}

func (s *server) listReels(w http.ResponseWriter, r *http.Request) {
	sess, _ := FromContext(r.Context())
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	grid, err := s.svc.Reels(r.Context(), sess.WorkspaceID, id, r.URL.Query().Get("after"))
	if err != nil {
		writeServiceError(w, "list reels", err)
		return
	}
	writeJSON(w, http.StatusOK, grid)
}

func (s *server) createWorkflow(w http.ResponseWriter, r *http.Request) {
	sess, _ := FromContext(r.Context())
	var in struct {
		AccountID int64  `json:"account_id"`
		MediaID   string `json:"media_id"`
	}
	if !readJSON(w, r, &in) {
		return
	}
	id, err := s.svc.CreateWorkflow(r.Context(), sess.WorkspaceID, in.AccountID, in.MediaID)
	if err != nil {
		writeServiceError(w, "create workflow", err)
		return
	}
	writeJSON(w, http.StatusCreated, map[string]int64{"id": id})
}

func (s *server) getWorkflow(w http.ResponseWriter, r *http.Request) {
	sess, _ := FromContext(r.Context())
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	wf, err := s.svc.GetWorkflow(r.Context(), sess.WorkspaceID, id)
	if err != nil {
		writeServiceError(w, "get workflow", err)
		return
	}
	writeJSON(w, http.StatusOK, wf)
}

func (s *server) updateWorkflow(w http.ResponseWriter, r *http.Request) {
	sess, _ := FromContext(r.Context())
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	var in DraftUpdate
	if !readJSON(w, r, &in) {
		return
	}
	if err := s.svc.UpdateWorkflow(r.Context(), sess.WorkspaceID, id, in); err != nil {
		writeServiceError(w, "update workflow", err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]int64{"id": id})
}

func (s *server) publishWorkflow(w http.ResponseWriter, r *http.Request) {
	sess, _ := FromContext(r.Context())
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	at, err := s.svc.PublishWorkflow(r.Context(), sess.WorkspaceID, id)
	if err != nil {
		writeServiceError(w, "publish workflow", err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"published_at": at})
}

// changeHandler serves pause, resume and unpublish: op runs the engine call and
// the answer is {"status": <the new status>}.
func (s *server) changeHandler(op func(*Service, context.Context, int64, int64) (string, error)) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		sess, _ := FromContext(r.Context())
		id, ok := pathID(w, r)
		if !ok {
			return
		}
		status, err := op(s.svc, r.Context(), sess.WorkspaceID, id)
		if err != nil {
			writeServiceError(w, "change workflow", err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]string{"status": status})
	})
}

// queryID reads an optional numeric query parameter; a bad one answers 400.
func queryID(w http.ResponseWriter, r *http.Request, name string) (*int64, bool) {
	v := r.URL.Query().Get(name)
	if v == "" {
		return nil, true
	}
	id, err := strconv.ParseInt(v, 10, 64)
	if err != nil {
		writeError(w, http.StatusBadRequest, name+" must be a number")
		return nil, false
	}
	return &id, true
}

func (s *server) listRuns(w http.ResponseWriter, r *http.Request) {
	sess, _ := FromContext(r.Context())
	var f RunFilter
	var ok bool
	for _, p := range []struct {
		name string
		dst  **int64
	}{{"workflow", &f.Workflow}, {"contact", &f.Contact}, {"before", &f.Before}} {
		if *p.dst, ok = queryID(w, r, p.name); !ok {
			return
		}
	}
	if st := r.URL.Query().Get("state"); st != "" {
		f.State = &st
	}
	runs, err := s.svc.Runs(r.Context(), sess.WorkspaceID, f)
	if err != nil {
		writeServiceError(w, "list runs", err)
		return
	}
	writeJSON(w, http.StatusOK, runs)
}

func (s *server) replayRun(w http.ResponseWriter, r *http.Request) {
	sess, _ := FromContext(r.Context())
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	st, err := s.svc.ReplayRun(r.Context(), sess.WorkspaceID, id)
	if err != nil {
		writeServiceError(w, "replay run", err)
		return
	}
	writeJSON(w, http.StatusOK, st)
}

func (s *server) resetRun(w http.ResponseWriter, r *http.Request) {
	sess, _ := FromContext(r.Context())
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	if err := s.svc.ResetRun(r.Context(), sess.WorkspaceID, id); err != nil {
		writeServiceError(w, "reset run", err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *server) listComments(w http.ResponseWriter, r *http.Request) {
	sess, _ := FromContext(r.Context())
	wf, ok := queryID(w, r, "workflow")
	if !ok {
		return
	}
	comments, err := s.svc.Comments(r.Context(), sess.WorkspaceID, wf)
	if err != nil {
		writeServiceError(w, "list comments", err)
		return
	}
	writeJSON(w, http.StatusOK, comments)
}

func (s *server) listQueues(w http.ResponseWriter, r *http.Request) {
	sess, _ := FromContext(r.Context())
	queues, err := s.svc.Queues(r.Context(), sess.WorkspaceID)
	if err != nil {
		writeServiceError(w, "list queues", err)
		return
	}
	writeJSON(w, http.StatusOK, queues)
}
