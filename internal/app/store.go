package app

import (
	"errors"

	"cobo.local/agent/internal/agent"
)

var ErrNotFound = errors.New("not found")
var ErrConflict = errors.New("a run is already active in this session")

type Job struct {
	Run
	Workspace string
	Profile   Profile
}

type Store interface {
	Sessions() ([]Session, error)
	Create(Session) error
	Session(string) (Session, error)
	SelectProfile(string, string) error
	Snapshot(string) (Snapshot, error)
	Submit(session, submission string, input string, profile Profile) (Run, error)
	Run(string) (Run, error)
	Claim() (Job, error)
	Finish(Run, string, string) error
	CancelQueued(string) (bool, error)
	Recover() error
	Context(string) ([]agent.Entry, agent.Checkpoint, error)
	Append(Run, agent.Message) (int64, error)
	Start(Run, agent.Call) error
	Output(Run, ToolOutput) error
	Result(Run, agent.Call, agent.Message, *agent.Execution) (int64, error)
	ToolLog(sessionID, callID string) (ToolLog, error)
	Compact(Run, agent.Checkpoint) error
	Events(string, int64) ([]Event, error)
	Profiles() ([]Profile, error)
	Profile(string) (Profile, error)
	SaveProfile(Profile) error
	Setting(string) (string, error)
	SetSetting(string, string) error
}
