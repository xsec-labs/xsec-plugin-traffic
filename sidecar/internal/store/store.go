package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"

	_ "modernc.org/sqlite"
)

const (
	dbFileName   = "traffic.db"
	defaultLimit = 100
	maxLimit     = 500
)

const schemaSQL = `
CREATE TABLE IF NOT EXISTS http_flows (
	id                      TEXT PRIMARY KEY,
	project_id              TEXT NOT NULL,
	assignment_id           TEXT NOT NULL,
	conversation_session_id TEXT NOT NULL,
	timestamp               INTEGER NOT NULL,
	scheme                  TEXT NOT NULL,
	host                    TEXT NOT NULL,
	port                    INTEGER NOT NULL,
	method                  TEXT NOT NULL,
	url                     TEXT NOT NULL,
	path                    TEXT NOT NULL,
	query                   TEXT,
	http_version            TEXT NOT NULL DEFAULT 'HTTP/1.1',
	request_headers_json    TEXT NOT NULL DEFAULT '[]',
	request_body            TEXT NOT NULL DEFAULT '',
	request_body_size       INTEGER NOT NULL DEFAULT 0,
	response_status         INTEGER,
	response_reason         TEXT,
	response_headers_json   TEXT NOT NULL DEFAULT '[]',
	response_body           TEXT NOT NULL DEFAULT '',
	response_body_size      INTEGER NOT NULL DEFAULT 0,
	response_body_truncated INTEGER NOT NULL DEFAULT 0,
	content_type            TEXT NOT NULL DEFAULT '',
	duration_ms             INTEGER NOT NULL DEFAULT 0,
	capture_source          TEXT NOT NULL DEFAULT 'replay',
	source_flow_id          TEXT
);
CREATE INDEX IF NOT EXISTS idx_http_flows_session_ts ON http_flows(conversation_session_id, timestamp DESC, id DESC);

CREATE TABLE IF NOT EXISTS http_replay_attempts (
	id                      TEXT PRIMARY KEY,
	conversation_session_id TEXT NOT NULL,
	assignment_id           TEXT NOT NULL,
	source_flow_id          TEXT NOT NULL,
	result_flow_id          TEXT,
	browser_session_id      TEXT,
	scheme                  TEXT NOT NULL,
	target_host             TEXT NOT NULL,
	target_port             INTEGER NOT NULL,
	host_header             TEXT NOT NULL,
	request_raw             TEXT NOT NULL,
	status                  TEXT NOT NULL,
	response_status         INTEGER,
	duration_ms             INTEGER,
	error                   TEXT,
	created_at              INTEGER NOT NULL,
	completed_at            INTEGER
);
CREATE INDEX IF NOT EXISTS idx_replay_attempts_session_source ON http_replay_attempts(conversation_session_id, source_flow_id, created_at ASC);
`

// Flow is a stored HTTP flow inside PLUGIN_DATA/traffic.db.
type Flow struct {
	ID                    string      `json:"flow_id"`
	ProjectID             string      `json:"project_id"`
	AssignmentID          string      `json:"run_id"`
	SessionID             string      `json:"conversation_session_id"`
	Timestamp             int64       `json:"timestamp"`
	Scheme                string      `json:"scheme"`
	Host                  string      `json:"host"`
	Port                  int64       `json:"port"`
	Method                string      `json:"method"`
	URL                   string      `json:"url"`
	Path                  string      `json:"path"`
	Query                 string      `json:"query,omitempty"`
	HTTPVersion           string      `json:"http_version"`
	RequestHeaders        [][2]string `json:"request_headers"`
	RequestBody           string      `json:"request_body"`
	RequestBodySize       int64       `json:"request_body_size"`
	ResponseStatus        *int64      `json:"status,omitempty"`
	ResponseReason        string      `json:"response_reason,omitempty"`
	ResponseHeaders       [][2]string `json:"response_headers"`
	ResponseBody          string      `json:"response_body"`
	ResponseBodySize      int64       `json:"response_body_size"`
	ResponseBodyTruncated bool        `json:"response_body_truncated"`
	ContentType           string      `json:"content_type,omitempty"`
	DurationMs            int64       `json:"duration_ms"`
	CaptureSource         string      `json:"capture_source"`
	SourceFlowID          string      `json:"source_flow_id,omitempty"`
}

// Attempt is a stored replay attempt record.
type Attempt struct {
	ID               string  `json:"id"`
	SessionID        string  `json:"conversation_session_id"`
	AssignmentID     string  `json:"run_id"`
	SourceFlowID     string  `json:"source_flow_id"`
	ResultFlowID     *string `json:"result_flow_id"`
	BrowserSessionID *string `json:"browser_session_id"`
	Scheme           string  `json:"scheme"`
	TargetHost       string  `json:"target_host"`
	TargetPort       int64   `json:"target_port"`
	HostHeader       string  `json:"host_header"`
	RequestRaw       string  `json:"request_raw"`
	Status           string  `json:"status"`
	ResponseStatus   *int64  `json:"response_status"`
	DurationMs       *int64  `json:"duration_ms"`
	Error            *string `json:"error"`
	CreatedAt        int64   `json:"created_at"`
	CompletedAt      *int64  `json:"completed_at"`
}

// Store wraps PLUGIN_DATA/traffic.db.
type Store struct {
	db *sql.DB
}

// Open initializes or opens PLUGIN_DATA/traffic.db.
func Open(ctx context.Context, dataDir string) (*Store, error) {
	if dataDir == "" {
		return nil, errors.New("store: dataDir is required")
	}
	if err := os.MkdirAll(dataDir, 0o700); err != nil {
		return nil, fmt.Errorf("store: mkdir %s: %w", dataDir, err)
	}
	dsn := filepath.Join(dataDir, dbFileName) + "?_pragma=journal_mode(WAL)&_pragma=busy_timeout(5000)"
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, fmt.Errorf("store: open sqlite: %w", err)
	}
	db.SetMaxOpenConns(1)
	if _, err := db.ExecContext(ctx, schemaSQL); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("store: init schema: %w", err)
	}
	return &Store{db: db}, nil
}

// Close closes the underlying SQLite connection.
func (s *Store) Close() error { return s.db.Close() }

// InsertFlow stores a captured or replayed HTTP flow.
func (s *Store) InsertFlow(ctx context.Context, f Flow) error {
	reqH, err := json.Marshal(nonNilPairs(f.RequestHeaders))
	if err != nil {
		return err
	}
	respH, err := json.Marshal(nonNilPairs(f.ResponseHeaders))
	if err != nil {
		return err
	}
	trunc := 0
	if f.ResponseBodyTruncated {
		trunc = 1
	}
	_, err = s.db.ExecContext(ctx, `INSERT INTO http_flows(
		id,project_id,assignment_id,conversation_session_id,timestamp,scheme,host,port,method,url,path,query,http_version,
		request_headers_json,request_body,request_body_size,response_status,response_reason,response_headers_json,
		response_body,response_body_size,response_body_truncated,content_type,duration_ms,capture_source,source_flow_id
	) VALUES(?1,?2,?3,?4,?5,?6,?7,?8,?9,?10,?11,?12,?13,?14,?15,?16,?17,?18,?19,?20,?21,?22,?23,?24,?25,?26)`,
		f.ID, f.ProjectID, f.AssignmentID, f.SessionID, f.Timestamp, f.Scheme, f.Host, f.Port, f.Method, f.URL, f.Path,
		nullIfEmpty(f.Query), f.HTTPVersion, string(reqH), f.RequestBody, f.RequestBodySize, f.ResponseStatus,
		nullIfEmpty(f.ResponseReason), string(respH), f.ResponseBody, f.ResponseBodySize, trunc,
		f.ContentType, f.DurationMs, f.CaptureSource, nullIfEmpty(f.SourceFlowID))
	return err
}

// GetFlow loads a single flow scoped to sessionID.
func (s *Store) GetFlow(ctx context.Context, sessionID, flowID string) (Flow, error) {
	row := s.db.QueryRowContext(ctx, flowSelectSQL+" WHERE conversation_session_id=?1 AND id=?2", sessionID, flowID)
	f, err := scanFlow(row)
	if errors.Is(err, sql.ErrNoRows) {
		return Flow{}, fmt.Errorf("当前会话中不存在该流量: %s", flowID)
	}
	return f, err
}

// ListFlows lists flows for sessionID ordered newest first.
func (s *Store) ListFlows(ctx context.Context, sessionID string, limit int) ([]Flow, error) {
	if limit <= 0 {
		limit = defaultLimit
	}
	if limit > maxLimit {
		limit = maxLimit
	}
	rows, err := s.db.QueryContext(ctx, flowSelectSQL+" WHERE conversation_session_id=?1 ORDER BY timestamp DESC, id DESC LIMIT ?2", sessionID, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]Flow, 0)
	for rows.Next() {
		f, err := scanFlow(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, f)
	}
	return out, rows.Err()
}

// InsertAttempt inserts a replay attempt row.
func (s *Store) InsertAttempt(ctx context.Context, a Attempt) error {
	_, err := s.db.ExecContext(ctx, `INSERT INTO http_replay_attempts(
		id,conversation_session_id,assignment_id,source_flow_id,result_flow_id,browser_session_id,
		scheme,target_host,target_port,host_header,request_raw,status,response_status,duration_ms,error,created_at,completed_at
	) VALUES(?1,?2,?3,?4,?5,?6,?7,?8,?9,?10,?11,?12,?13,?14,?15,?16,?17)`,
		a.ID, a.SessionID, a.AssignmentID, a.SourceFlowID, a.ResultFlowID, a.BrowserSessionID,
		a.Scheme, a.TargetHost, a.TargetPort, a.HostHeader, a.RequestRaw, a.Status,
		a.ResponseStatus, a.DurationMs, a.Error, a.CreatedAt, a.CompletedAt)
	return err
}

// ListAttempts returns replay attempts for a session and sourceFlowID.
func (s *Store) ListAttempts(ctx context.Context, sessionID, sourceFlowID string) ([]Attempt, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT id,conversation_session_id,assignment_id,source_flow_id,result_flow_id,browser_session_id,
		scheme,target_host,target_port,host_header,request_raw,status,response_status,duration_ms,error,created_at,completed_at
		FROM http_replay_attempts WHERE conversation_session_id=?1 AND source_flow_id=?2 ORDER BY created_at ASC, id ASC`, sessionID, sourceFlowID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]Attempt, 0)
	for rows.Next() {
		a, err := scanAttempt(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, a)
	}
	return out, rows.Err()
}

const flowSelectSQL = `SELECT id,project_id,assignment_id,conversation_session_id,timestamp,scheme,host,port,method,url,path,query,http_version,
	request_headers_json,request_body,request_body_size,response_status,response_reason,response_headers_json,
	response_body,response_body_size,response_body_truncated,content_type,duration_ms,capture_source,source_flow_id FROM http_flows`

func scanFlow(row interface{ Scan(...any) error }) (Flow, error) {
	var f Flow
	var query, reqH, respReason, respH, sourceFlow sql.NullString
	var respStatus sql.NullInt64
	var trunc int
	err := row.Scan(&f.ID, &f.ProjectID, &f.AssignmentID, &f.SessionID, &f.Timestamp, &f.Scheme, &f.Host, &f.Port,
		&f.Method, &f.URL, &f.Path, &query, &f.HTTPVersion, &reqH, &f.RequestBody, &f.RequestBodySize,
		&respStatus, &respReason, &respH, &f.ResponseBody, &f.ResponseBodySize, &trunc,
		&f.ContentType, &f.DurationMs, &f.CaptureSource, &sourceFlow)
	if err != nil {
		return Flow{}, err
	}
	f.Query = query.String
	f.ResponseReason = respReason.String
	f.SourceFlowID = sourceFlow.String
	f.ResponseBodyTruncated = trunc != 0
	if respStatus.Valid {
		v := respStatus.Int64
		f.ResponseStatus = &v
	}
	_ = json.Unmarshal([]byte(reqH.String), &f.RequestHeaders)
	_ = json.Unmarshal([]byte(respH.String), &f.ResponseHeaders)
	return f, nil
}

func scanAttempt(row interface{ Scan(...any) error }) (Attempt, error) {
	var a Attempt
	var resFlow, browserID, errMsg sql.NullString
	var respStatus, dur, completed sql.NullInt64
	err := row.Scan(&a.ID, &a.SessionID, &a.AssignmentID, &a.SourceFlowID, &resFlow, &browserID,
		&a.Scheme, &a.TargetHost, &a.TargetPort, &a.HostHeader, &a.RequestRaw, &a.Status,
		&respStatus, &dur, &errMsg, &a.CreatedAt, &completed)
	if err != nil {
		return Attempt{}, err
	}
	a.ResultFlowID = ptrString(resFlow)
	a.BrowserSessionID = ptrString(browserID)
	a.Error = ptrString(errMsg)
	a.ResponseStatus = ptrInt64(respStatus)
	a.DurationMs = ptrInt64(dur)
	a.CompletedAt = ptrInt64(completed)
	return a, nil
}

func nonNilPairs(in [][2]string) [][2]string {
	if in == nil {
		return [][2]string{}
	}
	return in
}

func nullIfEmpty(s string) any {
	if s == "" {
		return nil
	}
	return s
}

func ptrString(s sql.NullString) *string {
	if !s.Valid {
		return nil
	}
	v := s.String
	return &v
}

func ptrInt64(n sql.NullInt64) *int64 {
	if !n.Valid {
		return nil
	}
	v := n.Int64
	return &v
}
