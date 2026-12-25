package store

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"agentbox/internal/crypto"

	_ "modernc.org/sqlite"
)

var ErrNotFound = errors.New("not found")

type Store struct {
	db    *sql.DB
	vault *crypto.Vault
}

type Provider struct {
	Name      string
	APIKey    string
	UpdatedAt time.Time
}

type Profile struct {
	ID        string
	Name      string
	Env       string
	Context   string
	UpdatedAt time.Time
}

type Goal struct {
	ID           string
	Title        string
	Prompt       string
	Model        string
	Runner       string
	RunnerImage  string
	RunnerCmd    string
	LoopMode     string
	MaxIters     int
	Status       string
	StatusDetail string
	WakeAt       time.Time
	Iteration    int
	ReqCount     int64
	InputTokens  int64
	OutputTokens int64
	ContainerID  string
	VolumeName   string
	ProfileIDs   []string
	AdhocEnv     string
	AdhocContext string
	CreatedAt    time.Time
	UpdatedAt    time.Time
}

type GoalEvent struct {
	ID     int64
	GoalID string
	TS     time.Time
	Kind   string
	Text   string
}

func Open(dataDir string, vault *crypto.Vault) (*Store, error) {
	if err := os.MkdirAll(dataDir, 0o700); err != nil {
		return nil, err
	}
	dbPath := filepath.Join(dataDir, "agentbox.db")
	db, err := sql.Open("sqlite", dbPath+"?_pragma=journal_mode(WAL)&_pragma=busy_timeout(5000)&_pragma=foreign_keys(1)")
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	s := &Store{db: db, vault: vault}
	if err := s.migrate(); err != nil {
		_ = db.Close()
		return nil, err
	}
	return s, nil
}

func (s *Store) Close() error {
	return s.db.Close()
}

func (s *Store) migrate() error {
	stmts := []string{
		`CREATE TABLE IF NOT EXISTS providers (
			name TEXT PRIMARY KEY,
			api_key_enc BLOB NOT NULL,
			updated_at INTEGER NOT NULL
		)`,
		`CREATE TABLE IF NOT EXISTS profiles (
			id TEXT PRIMARY KEY,
			name TEXT UNIQUE NOT NULL,
			env_enc BLOB NOT NULL,
			context_enc BLOB NOT NULL,
			updated_at INTEGER NOT NULL
		)`,
		`CREATE TABLE IF NOT EXISTS goals (
			id TEXT PRIMARY KEY,
			title TEXT NOT NULL,
			prompt TEXT NOT NULL,
			model TEXT NOT NULL,
			runner TEXT NOT NULL,
			runner_image TEXT NOT NULL,
			runner_cmd TEXT NOT NULL,
			loop_mode TEXT NOT NULL,
			max_iters INTEGER NOT NULL,
			status TEXT NOT NULL,
			status_detail TEXT NOT NULL,
			wake_at INTEGER NOT NULL,
			iteration INTEGER NOT NULL,
			req_count INTEGER NOT NULL,
			input_tokens INTEGER NOT NULL,
			output_tokens INTEGER NOT NULL,
			container_id TEXT NOT NULL,
			volume_name TEXT NOT NULL,
			profiles_json TEXT NOT NULL,
			adhoc_env_enc BLOB,
			adhoc_ctx_enc BLOB,
			created_at INTEGER NOT NULL,
			updated_at INTEGER NOT NULL
		)`,
		`CREATE TABLE IF NOT EXISTS goal_events (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			goal_id TEXT NOT NULL,
			ts INTEGER NOT NULL,
			kind TEXT NOT NULL,
			text TEXT NOT NULL,
			FOREIGN KEY(goal_id) REFERENCES goals(id) ON DELETE CASCADE
		)`,
		`CREATE INDEX IF NOT EXISTS idx_goal_events_goal ON goal_events(goal_id, id)`,
	}
	for _, stmt := range stmts {
		if _, err := s.db.Exec(stmt); err != nil {
			return err
		}
	}
	return nil
}

func (s *Store) SeedProviders(seeds map[string]string) error {
	for name, key := range seeds {
		if key == "" {
			continue
		}
		_, err := s.GetProviderKey(name)
		if errors.Is(err, ErrNotFound) {
			if err := s.SetProviderKey(name, key); err != nil {
				return err
			}
		} else if err != nil {
			return err
		}
	}
	return nil
}

func (s *Store) SetProviderKey(name, apiKey string) error {
	enc, err := s.vault.Encrypt([]byte(apiKey))
	if err != nil {
		return err
	}
	now := time.Now().Unix()
	_, err = s.db.Exec(`INSERT INTO providers(name, api_key_enc, updated_at) VALUES(?,?,?)
		ON CONFLICT(name) DO UPDATE SET api_key_enc=excluded.api_key_enc, updated_at=excluded.updated_at`,
		name, enc, now)
	return err
}

func (s *Store) DeleteProviderKey(name string) error {
	_, err := s.db.Exec(`DELETE FROM providers WHERE name=?`, name)
	return err
}

func (s *Store) GetProviderKey(name string) (string, error) {
	var enc []byte
	err := s.db.QueryRow(`SELECT api_key_enc FROM providers WHERE name=?`, name).Scan(&enc)
	if errors.Is(err, sql.ErrNoRows) {
		return "", ErrNotFound
	}
	if err != nil {
		return "", err
	}
	dec, err := s.vault.Decrypt(enc)
	if err != nil {
		return "", err
	}
	return string(dec), nil
}

func (s *Store) ListProviders() ([]Provider, error) {
	rows, err := s.db.Query(`SELECT name, api_key_enc, updated_at FROM providers ORDER BY name`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Provider
	for rows.Next() {
		var name string
		var enc []byte
		var ts int64
		if err := rows.Scan(&name, &enc, &ts); err != nil {
			return nil, err
		}
		dec, err := s.vault.Decrypt(enc)
		if err != nil {
			return nil, err
		}
		out = append(out, Provider{Name: name, APIKey: string(dec), UpdatedAt: time.Unix(ts, 0)})
	}
	return out, rows.Err()
}

func (s *Store) SaveProfile(p Profile) error {
	envEnc, err := s.vault.Encrypt([]byte(p.Env))
	if err != nil {
		return err
	}
	ctxEnc, err := s.vault.Encrypt([]byte(p.Context))
	if err != nil {
		return err
	}
	now := time.Now().Unix()
	_, err = s.db.Exec(`INSERT INTO profiles(id, name, env_enc, context_enc, updated_at) VALUES(?,?,?,?,?)
		ON CONFLICT(id) DO UPDATE SET name=excluded.name, env_enc=excluded.env_enc, context_enc=excluded.context_enc, updated_at=excluded.updated_at`,
		p.ID, p.Name, envEnc, ctxEnc, now)
	return err
}

func (s *Store) GetProfile(id string) (Profile, error) {
	var p Profile
	var envEnc, ctxEnc []byte
	var ts int64
	err := s.db.QueryRow(`SELECT id, name, env_enc, context_enc, updated_at FROM profiles WHERE id=?`, id).
		Scan(&p.ID, &p.Name, &envEnc, &ctxEnc, &ts)
	if errors.Is(err, sql.ErrNoRows) {
		return Profile{}, ErrNotFound
	}
	if err != nil {
		return Profile{}, err
	}
	envDec, err := s.vault.Decrypt(envEnc)
	if err != nil {
		return Profile{}, err
	}
	ctxDec, err := s.vault.Decrypt(ctxEnc)
	if err != nil {
		return Profile{}, err
	}
	p.Env = string(envDec)
	p.Context = string(ctxDec)
	p.UpdatedAt = time.Unix(ts, 0)
	return p, nil
}

func (s *Store) ListProfiles() ([]Profile, error) {
	rows, err := s.db.Query(`SELECT id, name, env_enc, context_enc, updated_at FROM profiles ORDER BY name`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Profile
	for rows.Next() {
		var p Profile
		var envEnc, ctxEnc []byte
		var ts int64
		if err := rows.Scan(&p.ID, &p.Name, &envEnc, &ctxEnc, &ts); err != nil {
			return nil, err
		}
		envDec, err := s.vault.Decrypt(envEnc)
		if err != nil {
			return nil, err
		}
		ctxDec, err := s.vault.Decrypt(ctxEnc)
		if err != nil {
			return nil, err
		}
		p.Env = string(envDec)
		p.Context = string(ctxDec)
		p.UpdatedAt = time.Unix(ts, 0)
		out = append(out, p)
	}
	return out, rows.Err()
}

func (s *Store) DeleteProfile(id string) error {
	_, err := s.db.Exec(`DELETE FROM profiles WHERE id=?`, id)
	return err
}

func (s *Store) CreateGoal(g Goal) error {
	envEnc, err := s.vault.Encrypt([]byte(g.AdhocEnv))
	if err != nil {
		return err
	}
	ctxEnc, err := s.vault.Encrypt([]byte(g.AdhocContext))
	if err != nil {
		return err
	}
	profJSON, err := json.Marshal(g.ProfileIDs)
	if err != nil {
		return err
	}
	if g.CreatedAt.IsZero() {
		g.CreatedAt = time.Now()
	}
	if g.UpdatedAt.IsZero() {
		g.UpdatedAt = g.CreatedAt
	}
	var wakeUnix int64
	if !g.WakeAt.IsZero() {
		wakeUnix = g.WakeAt.Unix()
	}
	_, err = s.db.Exec(`INSERT INTO goals(
		id, title, prompt, model, runner, runner_image, runner_cmd, loop_mode, max_iters,
		status, status_detail, wake_at, iteration, req_count, input_tokens, output_tokens,
		container_id, volume_name, profiles_json, adhoc_env_enc, adhoc_ctx_enc, created_at, updated_at
	) VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
		g.ID, g.Title, g.Prompt, g.Model, g.Runner, g.RunnerImage, g.RunnerCmd, g.LoopMode, g.MaxIters,
		g.Status, g.StatusDetail, wakeUnix, g.Iteration, g.ReqCount, g.InputTokens, g.OutputTokens,
		g.ContainerID, g.VolumeName, string(profJSON), envEnc, ctxEnc, g.CreatedAt.Unix(), g.UpdatedAt.Unix())
	return err
}

func (s *Store) UpdateGoalState(id, status, detail string, wakeAt time.Time, iter int) error {
	var wakeUnix int64
	if !wakeAt.IsZero() {
		wakeUnix = wakeAt.Unix()
	}
	_, err := s.db.Exec(`UPDATE goals SET status=?, status_detail=?, wake_at=?, iteration=?, updated_at=? WHERE id=?`,
		status, detail, wakeUnix, iter, time.Now().Unix(), id)
	return err
}

func (s *Store) UpdateGoalContainer(id, containerID, volumeName string) error {
	_, err := s.db.Exec(`UPDATE goals SET container_id=?, volume_name=?, updated_at=? WHERE id=?`,
		containerID, volumeName, time.Now().Unix(), id)
	return err
}

func (s *Store) AddGoalUsage(id string, reqs, inTok, outTok int64) error {
	_, err := s.db.Exec(`UPDATE goals SET req_count=req_count+?, input_tokens=input_tokens+?, output_tokens=output_tokens+?, updated_at=? WHERE id=?`,
		reqs, inTok, outTok, time.Now().Unix(), id)
	return err
}

func (s *Store) GetGoal(id string) (Goal, error) {
	row := s.db.QueryRow(`SELECT
		id, title, prompt, model, runner, runner_image, runner_cmd, loop_mode, max_iters,
		status, status_detail, wake_at, iteration, req_count, input_tokens, output_tokens,
		container_id, volume_name, profiles_json, adhoc_env_enc, adhoc_ctx_enc, created_at, updated_at
		FROM goals WHERE id=?`, id)
	g, err := s.scanGoal(row)
	if errors.Is(err, sql.ErrNoRows) {
		return Goal{}, ErrNotFound
	}
	return g, err
}

func (s *Store) ListGoals() ([]Goal, error) {
	rows, err := s.db.Query(`SELECT
		id, title, prompt, model, runner, runner_image, runner_cmd, loop_mode, max_iters,
		status, status_detail, wake_at, iteration, req_count, input_tokens, output_tokens,
		container_id, volume_name, profiles_json, adhoc_env_enc, adhoc_ctx_enc, created_at, updated_at
		FROM goals ORDER BY created_at DESC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Goal
	for rows.Next() {
		g, err := s.scanGoal(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, g)
	}
	return out, rows.Err()
}

type scanner interface {
	Scan(dest ...any) error
}

func (s *Store) scanGoal(sc scanner) (Goal, error) {
	var g Goal
	var wakeUnix, createdUnix, updatedUnix int64
	var profJSON string
	var envEnc, ctxEnc []byte
	err := sc.Scan(
		&g.ID, &g.Title, &g.Prompt, &g.Model, &g.Runner, &g.RunnerImage, &g.RunnerCmd, &g.LoopMode, &g.MaxIters,
		&g.Status, &g.StatusDetail, &wakeUnix, &g.Iteration, &g.ReqCount, &g.InputTokens, &g.OutputTokens,
		&g.ContainerID, &g.VolumeName, &profJSON, &envEnc, &ctxEnc, &createdUnix, &updatedUnix,
	)
	if err != nil {
		return Goal{}, err
	}
	if profJSON != "" {
		if err := json.Unmarshal([]byte(profJSON), &g.ProfileIDs); err != nil {
			return Goal{}, fmt.Errorf("profiles json: %w", err)
		}
	}
	if len(envEnc) > 0 {
		dec, err := s.vault.Decrypt(envEnc)
		if err != nil {
			return Goal{}, err
		}
		g.AdhocEnv = string(dec)
	}
	if len(ctxEnc) > 0 {
		dec, err := s.vault.Decrypt(ctxEnc)
		if err != nil {
			return Goal{}, err
		}
		g.AdhocContext = string(dec)
	}
	if wakeUnix > 0 {
		g.WakeAt = time.Unix(wakeUnix, 0)
	}
	g.CreatedAt = time.Unix(createdUnix, 0)
	g.UpdatedAt = time.Unix(updatedUnix, 0)
	return g, nil
}

func (s *Store) DeleteGoal(id string) error {
	_, err := s.db.Exec(`DELETE FROM goals WHERE id=?`, id)
	return err
}

func (s *Store) AppendEvent(goalID, kind, text string) (GoalEvent, error) {
	now := time.Now()
	res, err := s.db.Exec(`INSERT INTO goal_events(goal_id, ts, kind, text) VALUES(?,?,?,?)`,
		goalID, now.UnixNano(), kind, text)
	if err != nil {
		return GoalEvent{}, err
	}
	id, _ := res.LastInsertId()
	return GoalEvent{ID: id, GoalID: goalID, TS: now, Kind: kind, Text: text}, nil
}

func (s *Store) ListEvents(goalID string, limit int) ([]GoalEvent, error) {
	if limit <= 0 {
		limit = 500
	}
	rows, err := s.db.Query(`SELECT id, goal_id, ts, kind, text FROM (
		SELECT id, goal_id, ts, kind, text FROM goal_events WHERE goal_id=? ORDER BY id DESC LIMIT ?
	) ORDER BY id ASC`, goalID, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []GoalEvent
	for rows.Next() {
		var e GoalEvent
		var ts int64
		if err := rows.Scan(&e.ID, &e.GoalID, &ts, &e.Kind, &e.Text); err != nil {
			return nil, err
		}
		e.TS = time.Unix(0, ts)
		out = append(out, e)
	}
	return out, rows.Err()
}
