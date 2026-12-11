package session

import (
	"os"
	"path/filepath"
	"strings"

	"github.com/xcfyl/cobo/internal/agent"
	"github.com/xcfyl/cobo/internal/app/model"
)

const (
	ModeReadOnly       = "read-only"
	ModeWorkspaceWrite = "workspace-write"
	ModeFullAccess     = "full-access"
)

func ValidMode(mode string) bool {
	return mode == ModeReadOnly || mode == ModeWorkspaceWrite || mode == ModeFullAccess
}

func ValidEffort(effort string) bool {
	switch strings.ToLower(strings.TrimSpace(effort)) {
	case "", "off", "low", "medium", "high", "max":
		return true
	default:
		return false
	}
}

type Session struct {
	ID             string `json:"id"`
	Title          string `json:"title"`
	Workspace      string `json:"workspace"`
	ProfileID      string `json:"profileId"`
	Mode           string `json:"mode"`
	Effort         string `json:"effort,omitempty"`
	Goal           string `json:"goal,omitempty"`
	GoalVerify     string `json:"goalVerify,omitempty"`
	Archived       bool   `json:"archived,omitempty"`
	ParentID       string `json:"parentId,omitempty"`
	ForkSeq        int64  `json:"forkSeq,omitempty"`
	WorktreeRepo   string `json:"worktreeRepo,omitempty"`
	WorktreeBranch string `json:"worktreeBranch,omitempty"`
	Created        string `json:"created"`
}

type CreateMeta struct {
	WorktreeRepo   string
	WorktreeBranch string
}

type ListFilter struct {
	Query    string
	Archived string // "", "false", "true", "all"
}

type Store interface {
	Sessions(ListFilter) ([]Session, error)
	Create(Session) error
	Session(string) (Session, error)
	SelectProfile(string, string) error
	SelectPermission(string, string) error
	SelectEffort(string, string) error
	SetGoal(id, text, verifyCmd string) (Session, error)
	ClearGoal(id string) (Session, error)
	UpdateSession(id string, title *string, archived *bool) (Session, error)
}

type ProfileResolver interface {
	Profile(id string) (model.Profile, error)
	DefaultID() (string, error)
}

type Service struct {
	sessions Store
	profiles ProfileResolver
}

func New(sessions Store, profiles ProfileResolver) *Service {
	return &Service{sessions: sessions, profiles: profiles}
}

func (s *Service) List(filter ListFilter) ([]Session, error) {
	filter.Query = strings.TrimSpace(filter.Query)
	filter.Archived = strings.ToLower(strings.TrimSpace(filter.Archived))
	if filter.Archived != "" && filter.Archived != "false" && filter.Archived != "true" && filter.Archived != "all" {
		return nil, model.InputError("archived filter must be false, true, or all")
	}
	return s.sessions.Sessions(filter)
}

func (s *Service) Update(id string, title *string, archived *bool) (Session, error) {
	var cleanTitle *string
	if title != nil {
		trimmed := strings.TrimSpace(*title)
		if trimmed == "" || len(trimmed) > 200 {
			return Session{}, model.InputError("provide a session title between 1 and 200 characters")
		}
		cleanTitle = &trimmed
	}
	if cleanTitle == nil && archived == nil {
		return Session{}, model.InputError("provide a title or archived state to update")
	}
	return s.sessions.UpdateSession(id, cleanTitle, archived)
}

func (s *Service) Get(id string) (Session, error) {
	return s.sessions.Session(id)
}

func (s *Service) Check(id string) error {
	_, err := s.sessions.Session(id)
	return err
}

func (s *Service) ValidateCreate(dir, title, profile, mode string) (root, cleanTitle, cleanProfile, cleanMode string, err error) {
	if strings.TrimSpace(dir) == "" {
		return "", "", "", "", model.InputError("enter the workspace directory")
	}
	mode = strings.TrimSpace(mode)
	if mode == "" {
		mode = ModeWorkspaceWrite
	}
	if !ValidMode(mode) {
		return "", "", "", "", model.InputError("select a supported execution mode (read-only, workspace-write, full-access)")
	}
	root, err = filepath.Abs(dir)
	if err != nil {
		return "", "", "", "", model.InputError("invalid workspace directory")
	}
	root, err = filepath.EvalSymlinks(root)
	if err != nil {
		return "", "", "", "", model.InputError("workspace directory does not exist")
	}
	info, err := os.Stat(root)
	if err != nil || !info.IsDir() {
		return "", "", "", "", model.InputError("workspace must be a directory")
	}
	if profile == "" {
		profile, err = s.profiles.DefaultID()
		if err != nil {
			return "", "", "", "", err
		}
	}
	if profile != "" {
		if _, err := s.profiles.Profile(profile); err != nil {
			return "", "", "", "", err
		}
	}
	title = strings.TrimSpace(title)
	if title == "" {
		title = filepath.Base(root)
	}
	return root, title, profile, mode, nil
}

func (s *Service) Create(dir, title, profile, mode string) (Session, error) {
	return s.CreateWithMeta(dir, title, profile, mode, CreateMeta{})
}

func (s *Service) CreateWithMeta(dir, title, profile, mode string, meta CreateMeta) (Session, error) {
	root, cleanTitle, cleanProfile, cleanMode, err := s.ValidateCreate(dir, title, profile, mode)
	if err != nil {
		return Session{}, err
	}
	entry := Session{
		ID:             agent.ID(),
		Title:          cleanTitle,
		Workspace:      root,
		ProfileID:      cleanProfile,
		Mode:           cleanMode,
		WorktreeRepo:   meta.WorktreeRepo,
		WorktreeBranch: meta.WorktreeBranch,
	}
	if err := s.sessions.Create(entry); err != nil {
		return Session{}, err
	}
	return s.sessions.Session(entry.ID)
}

func (s *Service) SelectProfile(sessionID, profileID string) error {
	if _, err := s.profiles.Profile(profileID); err != nil {
		return err
	}
	return s.sessions.SelectProfile(sessionID, profileID)
}

func (s *Service) SelectPermission(sessionID, permission string) error {
	permission = strings.TrimSpace(permission)
	if !ValidMode(permission) {
		return model.InputError("select a supported permission mode (read-only, workspace-write, full-access)")
	}
	return s.sessions.SelectPermission(sessionID, permission)
}

func (s *Service) SelectEffort(sessionID, effort string) error {
	effort = strings.ToLower(strings.TrimSpace(effort))
	if !ValidEffort(effort) {
		return model.InputError("select a supported effort level (off, low, medium, high, max, or empty to inherit default)")
	}
	return s.sessions.SelectEffort(sessionID, effort)
}

func (s *Service) SetGoal(sessionID, text, verifyCmd string) (Session, error) {
	text = strings.TrimSpace(text)
	verifyCmd = strings.TrimSpace(verifyCmd)
	if text == "" || len(text) > 4000 {
		return Session{}, model.InputError("provide a session goal between 1 and 4000 characters")
	}
	if len(verifyCmd) > 1000 {
		return Session{}, model.InputError("goal verification command must be at most 1000 characters")
	}
	return s.sessions.SetGoal(sessionID, text, verifyCmd)
}

func (s *Service) ClearGoal(sessionID string) (Session, error) {
	return s.sessions.ClearGoal(sessionID)
}
