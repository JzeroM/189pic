package store

import (
	"database/sql"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"github.com/JzeroM/189pic/internal/cloud189"
)

// CloudAccount is a Quark / Tianyi / local_quark account stored in the DB.
type CloudAccount struct {
	ID          int64           `json:"id"`
	Provider    string          `json:"provider"` // quark / tianyi / local_quark
	Name        string          `json:"name"`
	Remark      string          `json:"remark"`
	Cookie      string          `json:"-"`
	Username    string          `json:"username,omitempty"`
	Password    string          `json:"-"`
	Token       *cloud189.Token `json:"-"`
	Status      string          `json:"status"`
	LastError   string          `json:"lastError,omitempty"`
	LastCheckAt int64           `json:"lastCheckAt"`
	IsDefault   bool            `json:"isDefault"`
	CreatedAt   time.Time       `json:"createdAt"`
	UpdatedAt   time.Time       `json:"updatedAt"`
}

func (s *Store) CloudAccounts(provider string) ([]CloudAccount, error) {
	q := `SELECT id, provider, name, remark, cookie, username, password, token_json, status, last_error, last_check_at, is_default, created_at, updated_at FROM cloud_accounts`
	var rows *sql.Rows
	var err error
	if provider != "" {
		rows, err = s.db.Query(q+` WHERE provider=? ORDER BY is_default DESC, id`, provider)
	} else {
		rows, err = s.db.Query(q + ` ORDER BY provider, is_default DESC, id`)
	}
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]CloudAccount, 0, 8)
	for rows.Next() {
		var a CloudAccount
		var tok string
		var created, updated int64
		var def int
		if err := rows.Scan(&a.ID, &a.Provider, &a.Name, &a.Remark, &a.Cookie, &a.Username, &a.Password, &tok, &a.Status, &a.LastError, &a.LastCheckAt, &def, &created, &updated); err != nil {
			return nil, err
		}
		if strings.TrimSpace(tok) != "" {
			var t cloud189.Token
			if json.Unmarshal([]byte(tok), &t) == nil {
				a.Token = &t
			}
		}
		a.IsDefault = def == 1
		a.CreatedAt = time.Unix(created, 0)
		a.UpdatedAt = time.Unix(updated, 0)
		out = append(out, a)
	}
	return out, rows.Err()
}

func (s *Store) CloudAccount(id int64) (*CloudAccount, error) {
	list, err := s.CloudAccounts("")
	if err != nil {
		return nil, err
	}
	for i := range list {
		if list[i].ID == id {
			return &list[i], nil
		}
	}
	return nil, sql.ErrNoRows
}

func (s *Store) SaveCloudAccount(a *CloudAccount) (int64, error) {
	now := time.Now().Unix()
	tok := ""
	if a.Token != nil {
		if raw, err := json.Marshal(a.Token); err == nil {
			tok = string(raw)
		}
	}
	if a.Provider == "" {
		a.Provider = "quark"
	}
	if a.ID == 0 {
		// The first account of a provider becomes its default automatically.
		isDefault := a.IsDefault
		if !isDefault {
			var n int
			_ = s.db.QueryRow(`SELECT COUNT(*) FROM cloud_accounts WHERE provider=? AND is_default=1`, a.Provider).Scan(&n)
			isDefault = n == 0
		}
		if isDefault {
			_, _ = s.db.Exec(`UPDATE cloud_accounts SET is_default=0 WHERE provider=?`, a.Provider)
		}
		def := 0
		if isDefault {
			def = 1
		}
		res, err := s.db.Exec(`INSERT INTO cloud_accounts(provider, name, remark, cookie, username, password, token_json, status, last_error, last_check_at, is_default, created_at, updated_at)
			VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?)`, a.Provider, a.Name, a.Remark, a.Cookie, a.Username, a.Password, tok, a.Status, a.LastError, a.LastCheckAt, def, now, now)
		if err != nil {
			return 0, err
		}
		a.IsDefault = isDefault
		return res.LastInsertId()
	}
	// Empty secret fields keep existing values.
	if a.Cookie == "" || a.Password == "" || a.Username == "" || tok == "" {
		if old, err := s.CloudAccount(a.ID); err == nil {
			if a.Cookie == "" {
				a.Cookie = old.Cookie
			}
			if a.Password == "" {
				a.Password = old.Password
			}
			if a.Username == "" {
				a.Username = old.Username
			}
			if tok == "" && old.Token != nil {
				if raw, err := json.Marshal(old.Token); err == nil {
					tok = string(raw)
				}
			}
		}
	}
	_, err := s.db.Exec(`UPDATE cloud_accounts SET name=?, remark=?, cookie=?, username=?, password=?, token_json=?, status=?, last_error=?, last_check_at=?, updated_at=? WHERE id=?`,
		a.Name, a.Remark, a.Cookie, a.Username, a.Password, tok, a.Status, a.LastError, a.LastCheckAt, now, a.ID)
	return a.ID, err
}

func (s *Store) UpdateCloudAccountState(id int64, status, lastError string, checkAt int64) error {
	if checkAt == 0 {
		checkAt = time.Now().Unix()
	}
	_, err := s.db.Exec(`UPDATE cloud_accounts SET status=?, last_error=?, last_check_at=?, updated_at=? WHERE id=?`, status, lastError, checkAt, checkAt, id)
	return err
}

func (s *Store) SetCloudAccountQuarkCookie(id int64, cookie string) error {
	_, err := s.db.Exec(`UPDATE cloud_accounts SET cookie=?, updated_at=? WHERE id=?`, cookie, time.Now().Unix(), id)
	return err
}

func (s *Store) SetCloudAccountTianyiToken(id int64, t cloud189.Token) error {
	raw, _ := json.Marshal(t)
	_, err := s.db.Exec(`UPDATE cloud_accounts SET token_json=?, updated_at=? WHERE id=?`, string(raw), time.Now().Unix(), id)
	return err
}

// ClearCloudAccountTianyiToken drops a saved session (used when credentials
// change and the old token must no longer be treated as logged in).
func (s *Store) ClearCloudAccountTianyiToken(id int64) error {
	_, err := s.db.Exec(`UPDATE cloud_accounts SET token_json='', updated_at=? WHERE id=?`, time.Now().Unix(), id)
	return err
}

func (s *Store) CloudAccountUsageCount(id int64) (int, error) {
	a, err := s.CloudAccount(id)
	if err != nil {
		return 0, err
	}
	var n int
	switch a.Provider {
	case "local_quark":
		err = s.db.QueryRow(`SELECT COUNT(*) FROM share_tasks WHERE quark_account_id=?`, id).Scan(&n)
	case "quark":
		err = s.db.QueryRow(`SELECT COUNT(*) FROM jobs WHERE quark_account_id=?`, id).Scan(&n)
	case "tianyi":
		err = s.db.QueryRow(`SELECT COUNT(*) FROM jobs WHERE tianyi_account_id=?`, id).Scan(&n)
	}
	return n, err
}

func (s *Store) DeleteCloudAccount(id int64) error {
	a, err := s.CloudAccount(id)
	if err != nil {
		return errors.New("账号不存在")
	}
	if n, _ := s.CloudAccountUsageCount(id); n > 0 {
		return errors.New("账号仍被任务引用，请先修改关联任务")
	}
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.Exec(`DELETE FROM cloud_accounts WHERE id=?`, id); err != nil {
		return err
	}
	if a.IsDefault {
		var next int64
		if err := tx.QueryRow(`SELECT COALESCE(MIN(id),0) FROM cloud_accounts WHERE provider=?`, a.Provider).Scan(&next); err != nil {
			return err
		}
		if next > 0 {
			if _, err := tx.Exec(`UPDATE cloud_accounts SET is_default=1 WHERE id=?`, next); err != nil {
				return err
			}
		}
	}
	return tx.Commit()
}

// SetDefaultCloudAccount atomically makes id the only default of its provider.
func (s *Store) SetDefaultCloudAccount(id int64) error {
	a, err := s.CloudAccount(id)
	if err != nil {
		return errors.New("账号不存在")
	}
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.Exec(`UPDATE cloud_accounts SET is_default=CASE WHEN id=? THEN 1 ELSE 0 END WHERE provider=?`, id, a.Provider); err != nil {
		return err
	}
	return tx.Commit()
}

// DefaultCloudAccount returns the provider's default account, falling back to
// the earliest account when none is flagged.
func (s *Store) DefaultCloudAccount(provider string) (*CloudAccount, error) {
	list, err := s.CloudAccounts(provider)
	if err != nil || len(list) == 0 {
		return nil, err
	}
	for i := range list {
		if list[i].IsDefault {
			return &list[i], nil
		}
	}
	return &list[0], nil
}

// TransferNode is one VPS transfer module node configured in the workbench.
type TransferNode struct {
	ID          int64  `json:"id"`
	Name        string `json:"name"`
	URL         string `json:"url"`
	Token       string `json:"-"`
	Remark      string `json:"remark"`
	Enabled     bool   `json:"enabled"`
	IsDefault   bool   `json:"isDefault"`
	LastCheckAt int64  `json:"lastCheckAt"`
	LastStatus  string `json:"lastStatus"`
}

func (s *Store) TransferNodes() ([]TransferNode, error) {
	rows, err := s.db.Query(`SELECT id, name, url, token, remark, enabled, is_default, last_check_at, last_status FROM transfer_nodes ORDER BY is_default DESC, id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]TransferNode, 0, 4)
	for rows.Next() {
		var n TransferNode
		var en, def int
		if err := rows.Scan(&n.ID, &n.Name, &n.URL, &n.Token, &n.Remark, &en, &def, &n.LastCheckAt, &n.LastStatus); err != nil {
			return nil, err
		}
		n.Enabled = en == 1
		n.IsDefault = def == 1
		out = append(out, n)
	}
	return out, rows.Err()
}

func (s *Store) TransferNode(id int64) (*TransferNode, error) {
	list, err := s.TransferNodes()
	if err != nil {
		return nil, err
	}
	for i := range list {
		if list[i].ID == id {
			return &list[i], nil
		}
	}
	return nil, sql.ErrNoRows
}

func (s *Store) DefaultTransferNode() (*TransferNode, error) {
	list, err := s.TransferNodes()
	if err != nil || len(list) == 0 {
		return nil, sql.ErrNoRows
	}
	for i := range list {
		if list[i].IsDefault {
			return &list[i], nil
		}
	}
	return &list[0], nil
}

func (s *Store) SaveTransferNode(n *TransferNode) (int64, error) {
	now := time.Now().Unix()
	en, def := 0, 0
	if n.Enabled {
		en = 1
	}
	if n.IsDefault {
		def = 1
	}
	tx, err := s.db.Begin()
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	if def == 1 {
		_, _ = tx.Exec(`UPDATE transfer_nodes SET is_default=0`)
	}
	if n.ID == 0 {
		res, err := tx.Exec(`INSERT INTO transfer_nodes(name, url, token, remark, enabled, is_default, created_at, updated_at) VALUES(?,?,?,?,?,?,?,?)`,
			n.Name, n.URL, n.Token, n.Remark, en, def, now, now)
		if err != nil {
			return 0, err
		}
		if err := tx.Commit(); err != nil {
			return 0, err
		}
		return res.LastInsertId()
	}
	if n.Token == "" {
		var oldTok string
		_ = tx.QueryRow(`SELECT token FROM transfer_nodes WHERE id=?`, n.ID).Scan(&oldTok)
		n.Token = oldTok
	}
	if _, err := tx.Exec(`UPDATE transfer_nodes SET name=?, url=?, token=?, remark=?, enabled=?, is_default=?, updated_at=? WHERE id=?`,
		n.Name, n.URL, n.Token, n.Remark, en, def, now, n.ID); err != nil {
		return 0, err
	}
	if err := tx.Commit(); err != nil {
		return 0, err
	}
	return n.ID, nil
}

func (s *Store) UpdateTransferNodeState(id int64, status string, checkAt int64) error {
	if checkAt == 0 {
		checkAt = time.Now().Unix()
	}
	_, err := s.db.Exec(`UPDATE transfer_nodes SET last_status=?, last_check_at=?, updated_at=? WHERE id=?`, status, checkAt, checkAt, id)
	return err
}

func (s *Store) DeleteTransferNode(id int64) error {
	var n int
	_ = s.db.QueryRow(`SELECT COUNT(*) FROM share_tasks WHERE transfer_node_id=?`, id).Scan(&n)
	if n > 0 {
		return errors.New("节点仍被分享任务引用，请先修改关联任务")
	}
	_, err := s.db.Exec(`DELETE FROM transfer_nodes WHERE id=?`, id)
	return err
}

// TransferNodeUsageCount counts share tasks bound to a transfer node.
func (s *Store) TransferNodeUsageCount(id int64) (int, error) {
	var n int
	err := s.db.QueryRow(`SELECT COUNT(*) FROM share_tasks WHERE transfer_node_id=?`, id).Scan(&n)
	return n, err
}

// ShareTasksByTransferJob counts share tasks bound to a job/node.
func (s *Store) ShareTaskCountByTransferJob(nodeID, jobID int64) (int, error) {
	var n int
	err := s.db.QueryRow(`SELECT COUNT(*) FROM share_tasks WHERE transfer_node_id=? AND transfer_job_id=?`, nodeID, jobID).Scan(&n)
	return n, err
}

// EnsureDefaultAccounts creates default accounts from legacy config if none exist.
func (s *Store) EnsureDefaultAccounts() error {
	cfg := s.Config()
	now := time.Now().Unix()
	if list, _ := s.CloudAccounts("quark"); len(list) == 0 && strings.TrimSpace(cfg.QuarkCookie) != "" {
		res, err := s.db.Exec(`INSERT INTO cloud_accounts(provider, name, remark, cookie, status, is_default, created_at, updated_at) VALUES('quark','默认夸克账号','从旧配置迁移',?,'',1,?,?)`, cfg.QuarkCookie, now, now)
		if err != nil {
			return err
		}
		if id, _ := res.LastInsertId(); id > 0 {
			_, _ = s.db.Exec(`UPDATE jobs SET quark_account_id=? WHERE quark_account_id=0`, id)
		}
	}
	if list, _ := s.CloudAccounts("tianyi"); len(list) == 0 && (strings.TrimSpace(cfg.TianyiUsername) != "" || cfg.TianyiToken != nil) {
		tok := ""
		if cfg.TianyiToken != nil {
			if raw, err := json.Marshal(cfg.TianyiToken); err == nil {
				tok = string(raw)
			}
		}
		res, err := s.db.Exec(`INSERT INTO cloud_accounts(provider, name, remark, username, password, token_json, status, is_default, created_at, updated_at) VALUES('tianyi','默认天翼账号','从旧配置迁移',?,?,?,'',1,?,?)`,
			cfg.TianyiUsername, cfg.TianyiPassword, tok, now, now)
		if err != nil {
			return err
		}
		if id, _ := res.LastInsertId(); id > 0 {
			_, _ = s.db.Exec(`UPDATE jobs SET tianyi_account_id=? WHERE tianyi_account_id=0`, id)
		}
	}
	return nil
}

// EnsureDefaultLocalQuarkAccount returns the current default local_quark
// account id (or the first existing one), without auto-creating a placeholder.
// A zero id means the user has not added any local Quark account yet.
func (s *Store) EnsureDefaultLocalQuarkAccount() (int64, error) {
	list, err := s.CloudAccounts("local_quark")
	if err != nil || len(list) == 0 {
		return 0, err
	}
	id := list[0].ID
	for _, a := range list {
		if a.IsDefault {
			id = a.ID
			break
		}
	}
	if !list[0].IsDefault && allAccountsNotDefault(list) {
		_ = s.SetDefaultCloudAccount(id)
	}
	return id, nil
}

// CleanupLegacyLocalPlaceholder removes the old auto-seeded empty
// "本地默认夸克账号" card left by earlier versions, but only when it has no
// credential and is not referenced by any share task.
func (s *Store) CleanupLegacyLocalPlaceholder() {
	list, _ := s.CloudAccounts("local_quark")
	for _, a := range list {
		if a.Name != "本地默认夸克账号" || strings.TrimSpace(a.Cookie) != "" {
			continue
		}
		if n, _ := s.CloudAccountUsageCount(a.ID); n == 0 {
			_ = s.DeleteCloudAccount(a.ID)
		}
	}
}

// EnsureDefaultTransferNode migrates legacy TransferURL/Token into a node.
func (s *Store) EnsureDefaultTransferNode() (*TransferNode, error) {
	if list, _ := s.TransferNodes(); len(list) > 0 {
		n, err := s.DefaultTransferNode()
		if err == nil && n != nil {
			_, _ = s.db.Exec(`UPDATE share_tasks SET transfer_node_id=? WHERE transfer_node_id=0 AND transfer_job_id>0`, n.ID)
		}
		return n, err
	}
	cfg := s.Config()
	if strings.TrimSpace(cfg.TransferURL) == "" {
		return nil, sql.ErrNoRows
	}
	now := time.Now().Unix()
	res, err := s.db.Exec(`INSERT INTO transfer_nodes(name, url, token, remark, enabled, is_default, created_at, updated_at) VALUES('默认 VPS',?,?,'从旧配置迁移',1,1,?,?)`,
		strings.TrimRight(strings.TrimSpace(cfg.TransferURL), "/"), cfg.TransferToken, now, now)
	if err != nil {
		return nil, err
	}
	id, _ := res.LastInsertId()
	_, _ = s.db.Exec(`UPDATE share_tasks SET transfer_node_id=? WHERE transfer_node_id=0 AND transfer_job_id>0`, id)
	return s.TransferNode(id)
}

func allAccountsNotDefault(list []CloudAccount) bool {
	for _, a := range list {
		if a.IsDefault {
			return false
		}
	}
	return true
}
