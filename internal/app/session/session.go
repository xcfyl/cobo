package session

import (
	"os"
	"path/filepath"
	"strings"

	"cobo.local/agent/internal/agent"
	"cobo.local/agent/internal/app/model"
)

type Session struct {
	ID        string `json:"id"`
	Title     string `json:"title"`
	Workspace string `json:"workspace"`
	ProfileID string `json:"profileId"`
	Created   string `json:"created"`
}

type Store interface {
	Sessions() ([]Session, error)
	Create(Session) error
	Session(string) (Session, error)
	SelectProfile(string, string) error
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

func (s *Service) List() ([]Session, error) {
	return s.sessions.Sessions()
}

func (s *Service) Get(id string) (Session, error) {
	return s.sessions.Session(id)
}

func (s *Service) Check(id string) error {
	_, err := s.sessions.Session(id)
	return err
}

func (s *Service) Create(dir, title, profile string) (Session, error) {
	if strings.TrimSpace(dir) == "" {
		return Session{}, model.InputError("enter the workspace directory")
	}
	root, err := filepath.Abs(dir)
	if err != nil {
		return Session{}, model.InputError("invalid workspace directory")
	}
	root, err = filepath.EvalSymlinks(root)
	if err != nil {
		return Session{}, model.InputError("workspace directory does not exist")
	}
	info, err := os.Stat(root)
	if err != nil || !info.IsDir() {
		return Session{}, model.InputError("workspace must be a directory")
	}
	if profile == "" {
		profile, err = s.profiles.DefaultID()
		if err != nil {
			return Session{}, err
		}
	}
	if profile != "" {
		if _, err := s.profiles.Profile(profile); err != nil {
			return Session{}, err
		}
	}
	title = strings.TrimSpace(title)
	if title == "" {
		title = filepath.Base(root)
	}
	entry := Session{ID: agent.ID(), Title: title, Workspace: root, ProfileID: profile}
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
