package emby

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"

	"github.com/JzeroM/189pic/internal/cloud189"
)

// Cloud is the subset of the 189 client used by scanning and playback.
type Cloud interface {
	List(ctx context.Context, folderID string) ([]cloud189.Entry, error)
	ResolveDir(ctx context.Context, path string) (string, error)
	EnsureDir(ctx context.Context, path string) (string, error)
	RestoreCAS(ctx context.Context, opts cloud189.RestoreCASOptions) (*cloud189.Entry, error)
	GetDownloadURL(ctx context.Context, fileID string) (string, error)
	ReadFile(ctx context.Context, fileID string, maxBytes int64) ([]byte, error)
	DeleteFile(ctx context.Context, id, name string) error
}

// AccountManager owns local Tianyi accounts, QR login sessions and 189 clients.
type AccountManager struct {
	st      *Store
	mu      sync.Mutex
	clients map[int64]*cloud189.Client
	qr      map[int64]*cloud189.Client
}

func NewAccountManager(st *Store) *AccountManager {
	return &AccountManager{st: st, clients: map[int64]*cloud189.Client{}, qr: map[int64]*cloud189.Client{}}
}

func (m *AccountManager) Client(accountID int64) (Cloud, error) {
	m.mu.Lock()
	if c := m.clients[accountID]; c != nil {
		m.mu.Unlock()
		return c, nil
	}
	m.mu.Unlock()
	a, err := m.st.Account(accountID)
	if err != nil {
		return nil, errors.New("天翼账号不存在")
	}
	c := cloud189.New(cloud189.Options{
		Username: a.Name,
		Token:    a.Token,
		OnToken: func(t cloud189.Token) {
			_ = m.st.SetAccountToken(accountID, t)
		},
	})
	m.mu.Lock()
	if existing := m.clients[accountID]; existing != nil {
		m.mu.Unlock()
		return existing, nil
	}
	m.clients[accountID] = c
	m.mu.Unlock()
	return c, nil
}

func (m *AccountManager) ConcreteClient(accountID int64) (*cloud189.Client, error) {
	cl, err := m.Client(accountID)
	if err != nil {
		return nil, err
	}
	return cl.(*cloud189.Client), nil
}

func (m *AccountManager) Invalidate(accountID int64) {
	m.mu.Lock()
	delete(m.clients, accountID)
	delete(m.qr, accountID)
	m.mu.Unlock()
}

func (m *AccountManager) ResetQR(accountID int64) {
	m.mu.Lock()
	delete(m.qr, accountID)
	m.mu.Unlock()
}

func (m *AccountManager) StartQR(ctx context.Context, accountID int64) (string, error) {
	a, err := m.st.Account(accountID)
	if err != nil {
		return "", errors.New("天翼账号不存在")
	}
	c := cloud189.New(cloud189.Options{Username: a.Name, OnToken: func(t cloud189.Token) {
		_ = m.st.SetAccountToken(accountID, t)
	}})
	image, err := c.StartQRLogin(ctx)
	if err != nil {
		return "", err
	}
	m.mu.Lock()
	m.qr[accountID] = c
	m.mu.Unlock()
	return image, nil
}

func (m *AccountManager) PollQR(ctx context.Context, accountID int64) (cloud189.QRLoginState, error) {
	m.mu.Lock()
	c := m.qr[accountID]
	m.mu.Unlock()
	if c == nil {
		return cloud189.QRLoginState{Status: "expired", Message: "二维码已失效，请刷新"}, nil
	}
	state, err := c.PollQRLogin(ctx)
	if err != nil {
		m.ResetQR(accountID)
		return state, err
	}
	switch state.Status {
	case "success":
		a, _ := m.st.Account(accountID)
		if a != nil {
			if state.Account != "" {
				a.Username = state.Account
			}
			if tok := c.Token(); tok != nil && a.Username == "" {
				a.Username = tok.LoginName
			}
			raw := c.Token()
			a.Token = raw
			a.Status = "logged_in"
			a.LastError = ""
			_, _ = m.st.SaveAccount(a)
		}
		m.mu.Lock()
		delete(m.qr, accountID)
		delete(m.clients, accountID)
		m.mu.Unlock()
	case "expired", "error":
		m.ResetQR(accountID)
	}
	return state, nil
}

func (m *AccountManager) Test(ctx context.Context, accountID int64) error {
	cl, err := m.Client(accountID)
	if err != nil {
		return err
	}
	_, err = cl.List(ctx, cloud189.RootID)
	if err != nil {
		if strings.Contains(strings.ToLower(err.Error()), "登录") || cloud189.IsAuthError(err) {
			_ = m.st.UpdateAccountState(accountID, "error", err.Error())
		} else {
			_ = m.st.UpdateAccountState(accountID, "unreachable", err.Error())
		}
		return err
	}
	_ = m.st.UpdateAccountState(accountID, "logged_in", "")
	return nil
}

func (m *AccountManager) CheckLoggedIn(accountID int64) error {
	a, err := m.st.Account(accountID)
	if err != nil {
		return errors.New("天翼账号不存在")
	}
	if a.Token == nil || strings.TrimSpace(a.Token.SessionKey) == "" {
		return fmt.Errorf("天翼账号「%s」尚未扫码登录", a.Name)
	}
	return nil
}
