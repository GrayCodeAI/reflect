package daemon

import (
	"encoding/json"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/GrayCodeAI/reflect/internal/gitworktree"
	"github.com/GrayCodeAI/reflect/internal/mockup"
	"github.com/GrayCodeAI/reflect/internal/session"
	"github.com/GrayCodeAI/reflect/internal/spec"
)

const maxChildActionBodyBytes = 16 * 1024

func resolveDaemonChildWorktree(w http.ResponseWriter, r *http.Request) (*session.Session, *session.Session, string, gitworktree.WorktreeInfo, bool) {
	parentID := r.PathValue("id")
	childID := r.PathValue("childId")
	if parentID == "" || !validSessionID(parentID) || childID == "" || !validSessionID(childID) {
		writeJSON(w, http.StatusBadRequest, ErrorResponse{Error: "invalid session or child id", Code: "invalid_id"})
		return nil, nil, "", gitworktree.WorktreeInfo{}, false
	}
	parent, err := session.Load(parentID)
	if err != nil {
		writeSessionLoadError(w, parentID, err)
		return nil, nil, "", gitworktree.WorktreeInfo{}, false
	}
	child, err := session.Load(childID)
	if err != nil {
		writeSessionLoadError(w, childID, err)
		return nil, nil, "", gitworktree.WorktreeInfo{}, false
	}
	if child.ParentSessionID != parentID {
		writeJSON(w, http.StatusNotFound, ErrorResponse{Error: "child session does not belong to parent session", Code: "not_found"})
		return nil, nil, "", gitworktree.WorktreeInfo{}, false
	}
	repoDir := strings.TrimSpace(parent.CWD)
	if repoDir == "" {
		repoDir, _ = os.Getwd()
	}
	if strings.TrimSpace(child.CWD) == "" {
		writeJSON(w, http.StatusNotFound, ErrorResponse{Error: "child session has no preserved worktree path", Code: "no_worktree"})
		return nil, nil, "", gitworktree.WorktreeInfo{}, false
	}
	info, err := gitworktree.Inspect(r.Context(), repoDir, child.CWD, "")
	if err != nil || !info.Exists {
		detail := "worktree missing"
		if err != nil {
			detail = err.Error()
		}
		writeJSON(w, http.StatusNotFound, ErrorResponse{Error: "child worktree unavailable", Code: "worktree_missing", Details: detail})
		return nil, nil, "", gitworktree.WorktreeInfo{}, false
	}
	return parent, child, repoDir, info, true
}

func (s *Server) handleGetChildDiff(w http.ResponseWriter, r *http.Request) {
	parent, child, repoDir, info, ok := resolveDaemonChildWorktree(w, r)
	if !ok {
		return
	}
	diff, err := gitworktree.Diff(r.Context(), repoDir, child.CWD, info.BaseBranch)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, ErrorResponse{Error: "failed to diff child worktree", Code: "diff_failed", Details: err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, ChildDiffResponse{
		ChildID:  child.ID,
		ParentID: parent.ID,
		Branch:   info.Branch,
		BaseRef:  info.BaseBranch,
		Diff:     diff,
		Worktree: &info,
	})
}

func (s *Server) handleMergeChild(w http.ResponseWriter, r *http.Request) {
	parent, child, repoDir, info, ok := resolveDaemonChildWorktree(w, r)
	if !ok {
		return
	}
	if strings.TrimSpace(info.Branch) == "" || info.Branch == "HEAD" {
		writeJSON(w, http.StatusBadRequest, ErrorResponse{Error: "child worktree has no named branch to merge", Code: "no_branch"})
		return
	}

	var req ChildMergeRequest
	if r.Body != nil {
		dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxChildActionBodyBytes))
		if err := dec.Decode(&req); err != nil && err != io.EOF {
			writeJSON(w, http.StatusBadRequest, ErrorResponse{Error: "invalid JSON body", Code: "invalid_json"})
			return
		}
	}

	summary, err := gitworktree.Merge(r.Context(), repoDir, child.CWD, info.Branch, req.Strategy)
	if err != nil {
		writeJSON(w, http.StatusConflict, ErrorResponse{Error: err.Error(), Code: "merge_conflict"})
		return
	}
	writeJSON(w, http.StatusOK, ChildActionResponse{
		ChildID:  child.ID,
		ParentID: parent.ID,
		Action:   "merge",
		Branch:   info.Branch,
		Summary:  summary,
	})
}

func (s *Server) handleDropChild(w http.ResponseWriter, r *http.Request) {
	parent, child, repoDir, info, ok := resolveDaemonChildWorktree(w, r)
	if !ok {
		return
	}
	force := strings.EqualFold(strings.TrimSpace(r.URL.Query().Get("force")), "true")
	if err := gitworktree.RemoveWorktreeAndBranch(r.Context(), repoDir, child.CWD, info.Branch, force); err != nil {
		writeJSON(w, http.StatusConflict, ErrorResponse{Error: err.Error(), Code: "drop_blocked"})
		return
	}
	writeJSON(w, http.StatusOK, ChildActionResponse{
		ChildID:  child.ID,
		ParentID: parent.ID,
		Action:   "drop",
		Branch:   info.Branch,
		Summary:  "Removed child worktree and branch " + info.Branch,
	})
}

func (s *Server) handleGetSpecMockups(w http.ResponseWriter, _ *http.Request) {
	previews := mockup.DefaultManager().List()
	previewBySlug := make(map[string]mockup.PreviewInfo, len(previews))
	for _, p := range previews {
		previewBySlug[p.Slug] = p
	}

	specs := make([]SpecMockupDiskEntry, 0, len(previews))
	seen := make(map[string]struct{})
	if cwd, err := os.Getwd(); err == nil {
		root := filepath.Join(cwd, ".reflect", "specs")
		if dirs, readErr := os.ReadDir(root); readErr == nil {
			for _, d := range dirs {
				if !d.IsDir() || strings.HasPrefix(d.Name(), ".") {
					continue
				}
				slug := d.Name()
				specDir, sErr := spec.SpecDirInRepo(cwd, slug)
				if sErr != nil {
					continue
				}
				mockupsDir := filepath.Join(specDir, "mockups")
				files, fErr := mockup.ListFiles(mockupsDir)
				if fErr != nil || len(files) == 0 {
					continue
				}
				rec, approved, _ := mockup.LoadApproval(mockupsDir)
				entry := SpecMockupDiskEntry{
					Slug:     slug,
					Files:    files,
					Approved: approved,
					Notes:    rec.Notes,
				}
				if p, running := previewBySlug[slug]; running {
					entry.Running = true
					entry.URL = p.URL
					entry.Approved = p.Approved
				}
				seen[slug] = struct{}{}
				specs = append(specs, entry)
			}
		}
	}
	for _, p := range previews {
		if _, ok := seen[p.Slug]; ok {
			continue
		}
		specs = append(specs, SpecMockupDiskEntry{
			Slug:     p.Slug,
			Files:    p.Files,
			Approved: p.Approved,
			URL:      p.URL,
			Running:  true,
		})
	}
	sort.Slice(specs, func(i, j int) bool { return specs[i].Slug < specs[j].Slug })

	writeJSON(w, http.StatusOK, SpecMockupsResponse{
		Previews: previews,
		Specs:    specs,
	})
}

func (s *Server) handleStartSpecMockupPreview(w http.ResponseWriter, r *http.Request) {
	var req SpecMockupOpenRequest
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxChildActionBodyBytes))
	if err := dec.Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, ErrorResponse{Error: "invalid JSON body", Code: "invalid_json"})
		return
	}
	slug := strings.TrimSpace(req.Slug)
	cwd, err := os.Getwd()
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, ErrorResponse{Error: err.Error(), Code: "cwd_failed"})
		return
	}
	specDir, err := spec.SpecDirInRepo(cwd, slug)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, ErrorResponse{Error: err.Error(), Code: "invalid_slug"})
		return
	}
	mockupsDir := filepath.Join(specDir, "mockups")
	files, err := mockup.ListFiles(mockupsDir)
	if err != nil || len(files) == 0 {
		writeJSON(w, http.StatusNotFound, ErrorResponse{Error: "no mockup files found for spec", Code: "not_found"})
		return
	}
	srv, err := mockup.DefaultManager().Ensure(slug, mockupsDir)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, ErrorResponse{Error: err.Error(), Code: "mockup_server_failed"})
		return
	}
	_, approved, _ := mockup.LoadApproval(mockupsDir)
	writeJSON(w, http.StatusOK, mockup.PreviewInfo{
		Slug:     slug,
		Dir:      mockupsDir,
		URL:      srv.URL(),
		Files:    files,
		Approved: approved,
	})
}
