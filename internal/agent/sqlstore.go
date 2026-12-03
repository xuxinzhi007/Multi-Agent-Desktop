package agent

// sqlstore.go 是会话历史的 SQLite 存档。
// 与记忆库 memory.db 分开：本文件对应数据目录里的 sessions.db，
// 只存会话清单和完整对话历史，不存记忆/知识。

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"time"

	_ "modernc.org/sqlite"
)

const (
	sessionDBFileName      = "sessions.db"
	sessionDBSchemaVersion = "1"
)

// sessionDB 是会话历史库的句柄。零值不可用。
type sessionDB struct {
	db       *sql.DB
	path     string // sessions.db 的路径
	jsonPath string // 调用方传入的 agents.json 路径，供迁移和 JSON 回退定位
	ready    bool   // 已完成迁移（或全新库已就绪），可读可写
}

// sessionDBPath 返回与 agents.json 同目录的 sessions.db 路径。
func sessionDBPath(store string) string {
	if store == "" {
		return ""
	}
	return filepath.Join(filepath.Dir(store), sessionDBFileName)
}

func sessionDBExists(store string) bool {
	path := sessionDBPath(store)
	if path == "" {
		return false
	}
	st, err := os.Stat(path)
	return err == nil && st.Size() > 0
}

func openSessionDB(jsonPath string) (*sessionDB, error) {
	if jsonPath == "" {
		return nil, fmt.Errorf("session store: path is empty")
	}
	dbPath := sessionDBPath(jsonPath)
	if dir := filepath.Dir(dbPath); dir != "." && dir != "" {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return nil, err
		}
	}
	existed := false
	if st, err := os.Stat(dbPath); err == nil && st.Size() > 0 {
		existed = true
	}

	// modernc.org/sqlite 驱动名是 "sqlite"；pragma 走 DSN 查询参数。
	// 与 memory.db 同一套用法，但文件和 schema 完全独立。
	dsn := "file:" + filepath.ToSlash(dbPath) +
		"?_pragma=journal_mode(WAL)" +
		"&_pragma=foreign_keys(ON)" +
		"&_pragma=busy_timeout(5000)" +
		"&_pragma=synchronous(NORMAL)"
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, err
	}
	// 单连接：本进程只有一个写者，避免连接间忙等；跨进程靠 WAL + busy_timeout。
	db.SetMaxOpenConns(1)

	s := &sessionDB{db: db, path: dbPath, jsonPath: jsonPath}
	if err := s.initSchema(); err != nil {
		_ = db.Close()
		return nil, err
	}
	_ = os.Chmod(dbPath, 0o600)

	if err := s.ensureMigrated(); err != nil {
		_ = db.Close()
		if !existed {
			_ = os.Remove(dbPath)
			_ = os.Remove(dbPath + "-wal")
			_ = os.Remove(dbPath + "-shm")
		}
		return nil, err
	}
	s.ready = true
	return s, nil
}

func (s *sessionDB) close() error {
	if s == nil || s.db == nil {
		return nil
	}
	// 尽量把 WAL 收进主库，减少进程退出后目录里还在变的附属文件。
	_, _ = s.db.Exec(`PRAGMA wal_checkpoint(TRUNCATE)`)
	err := s.db.Close()
	s.db = nil
	s.ready = false
	return err
}

func (s *sessionDB) initSchema() error {
	ctx := context.Background()
	stmts := []string{
		`CREATE TABLE IF NOT EXISTS meta (
			key   TEXT PRIMARY KEY,
			value TEXT NOT NULL
		)`,
		`CREATE TABLE IF NOT EXISTS sessions (
			id         TEXT PRIMARY KEY,
			position   INTEGER NOT NULL DEFAULT 0,
			payload    TEXT NOT NULL,
			updated_at INTEGER NOT NULL
		)`,
		`CREATE INDEX IF NOT EXISTS sessions_position ON sessions(position)`,
	}
	for _, q := range stmts {
		if _, err := s.db.ExecContext(ctx, q); err != nil {
			return err
		}
	}
	return nil
}

func (s *sessionDB) setMeta(key, value string) error {
	_, err := s.db.Exec(`INSERT INTO meta(key, value) VALUES(?, ?)
		ON CONFLICT(key) DO UPDATE SET value=excluded.value`, key, value)
	return err
}

func (s *sessionDB) meta(key string) (string, bool) {
	var v string
	err := s.db.QueryRow(`SELECT value FROM meta WHERE key = ?`, key).Scan(&v)
	if err != nil {
		return "", false
	}
	return v, true
}

// ensureMigrated 在同一事务里完成 JSON → SQLite 的导入并打上 migrated=1。
// 可重复执行：已经迁完就直接返回。失败会回滚，不会把半份数据当成正式存档。
func (s *sessionDB) ensureMigrated() error {
	if s.jsonPath != "" {
		// 迁入期间挡住仍在写 agents.json 的旧路径，避免读到半份文件。
		return withStoreLock(s.jsonPath, s.ensureMigratedLocked)
	}
	return s.ensureMigratedLocked()
}

func (s *sessionDB) ensureMigratedLocked() error {
	ctx := context.Background()
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()

	var flag string
	err = tx.QueryRowContext(ctx, `SELECT value FROM meta WHERE key = 'migrated'`).Scan(&flag)
	if err == nil && flag == "1" {
		return tx.Commit()
	}
	if err != nil && err != sql.ErrNoRows {
		return err
	}

	agents, err := readStoreAgents(s.jsonPath)
	if err != nil {
		return err
	}
	if len(agents) == 0 {
		var n int
		if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM sessions`).Scan(&n); err != nil {
			return err
		}
		if n > 0 {
			// 库里已有行、JSON 不在了：当作已经迁完，避免空导入把数据清掉。
			if err := upsertMetaTx(tx, "schema_version", sessionDBSchemaVersion); err != nil {
				return err
			}
			if err := upsertMetaTx(tx, "migrated", "1"); err != nil {
				return err
			}
			return tx.Commit()
		}
	} else {
		if _, err := tx.ExecContext(ctx, `DELETE FROM sessions`); err != nil {
			return err
		}
		if err := insertSessionsTx(tx, agents); err != nil {
			return err
		}
	}

	now := fmt.Sprintf("%d", time.Now().Unix())
	for _, kv := range [][2]string{
		{"schema_version", sessionDBSchemaVersion},
		{"migrated", "1"},
		{"json_source", s.jsonPath},
		{"migrated_at", now},
	} {
		if err := upsertMetaTx(tx, kv[0], kv[1]); err != nil {
			return err
		}
	}
	if err := tx.Commit(); err != nil {
		return err
	}

	// 事务提交后再备份 JSON。这样中途崩溃时 agents.json 还在，下次会重试导入。
	s.backupJSONAfterMigrate()
	return nil
}

func upsertMetaTx(tx *sql.Tx, key, value string) error {
	_, err := tx.Exec(`INSERT INTO meta(key, value) VALUES(?, ?)
		ON CONFLICT(key) DO UPDATE SET value=excluded.value`, key, value)
	return err
}

func insertSessionsTx(tx *sql.Tx, agents []*Agent) error {
	now := time.Now().Unix()
	for i, a := range agents {
		if a == nil || a.ID == "" {
			continue
		}
		buf, err := json.Marshal(a)
		if err != nil {
			return err
		}
		if _, err := tx.Exec(`INSERT INTO sessions(id, position, payload, updated_at) VALUES(?, ?, ?, ?)
			ON CONFLICT(id) DO UPDATE SET position=excluded.position, payload=excluded.payload, updated_at=excluded.updated_at`,
			a.ID, i, string(buf), now); err != nil {
			return err
		}
	}
	return nil
}

// backupJSONAfterMigrate 把 agents.json 改名为 agents.json.bak（已有 bak 则不动原文件）。
// 备份失败不回滚数据库：之后不再写入 JSON，原文件最多成为一份冻结副本。
func (s *sessionDB) backupJSONAfterMigrate() {
	if s == nil || s.jsonPath == "" {
		return
	}
	if _, err := os.Stat(s.jsonPath); err != nil {
		return
	}
	bak := s.jsonPath + ".bak"
	if _, err := os.Stat(bak); err == nil {
		_ = s.setMeta("json_backup", bak)
		return
	}
	if err := os.Rename(s.jsonPath, bak); err != nil {
		return
	}
	_ = s.setMeta("json_backup", bak)
}

func (s *sessionDB) loadAll() ([]*Agent, error) {
	ctx := context.Background()
	rows, err := s.db.QueryContext(ctx, `SELECT payload FROM sessions ORDER BY position, id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []*Agent
	for rows.Next() {
		var payload string
		if err := rows.Scan(&payload); err != nil {
			return nil, err
		}
		var a Agent
		if err := json.Unmarshal([]byte(payload), &a); err != nil {
			return nil, err
		}
		if a.ID == "" {
			continue
		}
		out = append(out, &a)
	}
	return out, rows.Err()
}

func loadSessionsTx(tx *sql.Tx) ([]*Agent, error) {
	rows, err := tx.Query(`SELECT payload FROM sessions ORDER BY position, id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []*Agent
	for rows.Next() {
		var payload string
		if err := rows.Scan(&payload); err != nil {
			return nil, err
		}
		var a Agent
		if err := json.Unmarshal([]byte(payload), &a); err != nil {
			return nil, err
		}
		if a.ID == "" {
			continue
		}
		out = append(out, &a)
	}
	return out, rows.Err()
}

// saveMerged 在一个事务里读-合并-写：只覆盖本进程改过或新建的会话，
// 本进程删掉的会话去掉，其它进程写进去的会话原样保留。
func (s *sessionDB) saveMerged(ours map[string]*Agent, order []string, canon, ourHash map[string]string) ([]*Agent, error) {
	ctx := context.Background()
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()

	disk, err := loadSessionsTx(tx)
	if err != nil {
		return nil, err
	}
	out := mergeStoreAgents(disk, ours, order, canon, ourHash)
	if err := replaceMergedSessionsTx(tx, disk, out); err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return out, nil
}

func replaceMergedSessionsTx(tx *sql.Tx, disk, out []*Agent) error {
	keep := make(map[string]bool, len(out))
	now := time.Now().Unix()
	for i, a := range out {
		if a == nil || a.ID == "" {
			continue
		}
		buf, err := json.Marshal(a)
		if err != nil {
			return err
		}
		if _, err := tx.Exec(`INSERT INTO sessions(id, position, payload, updated_at) VALUES(?, ?, ?, ?)
			ON CONFLICT(id) DO UPDATE SET position=excluded.position, payload=excluded.payload, updated_at=excluded.updated_at`,
			a.ID, i, string(buf), now); err != nil {
			return err
		}
		keep[a.ID] = true
	}
	for _, d := range disk {
		if d == nil || d.ID == "" || keep[d.ID] {
			continue
		}
		if _, err := tx.Exec(`DELETE FROM sessions WHERE id = ?`, d.ID); err != nil {
			return err
		}
	}
	return nil
}

// ReadPersistedAgents 读出 store 路径上当前生效的会话快照。
// 同目录已有可用的 sessions.db 时读数据库，否则读 agents.json。
// 只用于测试和诊断，不会改文件、也不会启动会话 worker。
func ReadPersistedAgents(storePath string) ([]*Agent, error) {
	if storePath == "" {
		return nil, nil
	}
	if sessionDBExists(storePath) {
		s, err := openSessionDB(storePath)
		if err == nil && s != nil && s.ready {
			defer s.close()
			return s.loadAll()
		}
		if err != nil && !storeFileExists(storePath) {
			return nil, err
		}
	}
	return readStoreAgents(storePath)
}

func storeFileExists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}
