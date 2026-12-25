package service

import (
	"context"
	"errors"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/Tencent/WeKnora/internal/types"
)

// dingTalkLoginUserRepo is a purpose-built UserRepository fake for the
// LoginWithDingTalk shared login path: keyed by email, with hooks to
// simulate the concurrent-first-login unique-key race (design §5.3).
type dingTalkLoginUserRepo struct {
	usersByEmail map[string]*types.User
	// createUserErr, when set, fails the next CreateUser call once (then
	// resets) — standing in for the unique-email constraint being won by a
	// concurrent request.
	createUserErr error
	createCalls   int
}

func (r *dingTalkLoginUserRepo) CreateUser(_ context.Context, user *types.User) error {
	r.createCalls++
	if r.createUserErr != nil {
		err := r.createUserErr
		r.createUserErr = nil
		return err
	}
	r.usersByEmail[user.Email] = user
	return nil
}

func (r *dingTalkLoginUserRepo) GetUserByID(_ context.Context, id string) (*types.User, error) {
	for _, user := range r.usersByEmail {
		if user.ID == id {
			return user, nil
		}
	}
	return nil, errors.New("user not found")
}

func (r *dingTalkLoginUserRepo) GetUsersByIDs(context.Context, []string) (map[string]*types.User, error) {
	return nil, nil
}

func (r *dingTalkLoginUserRepo) GetUserByEmail(_ context.Context, email string) (*types.User, error) {
	if user, ok := r.usersByEmail[email]; ok {
		return user, nil
	}
	return nil, errors.New("user not found")
}

func (r *dingTalkLoginUserRepo) GetUserByUsername(context.Context, string) (*types.User, error) {
	return nil, nil
}

func (r *dingTalkLoginUserRepo) GetUserByTenantID(context.Context, uint64) (*types.User, error) {
	return nil, nil
}

func (r *dingTalkLoginUserRepo) UpdateUser(_ context.Context, user *types.User) error {
	if existing, ok := r.usersByEmail[user.Email]; ok {
		*existing = *user
	}
	return nil
}

func (r *dingTalkLoginUserRepo) SetUserActive(context.Context, string, string, bool) (*types.User, error) {
	return nil, nil
}

func (r *dingTalkLoginUserRepo) DeleteUser(context.Context, string) error { return nil }
func (r *dingTalkLoginUserRepo) ListUsers(context.Context, string, int, int) ([]*types.User, error) {
	return nil, nil
}
func (r *dingTalkLoginUserRepo) ListSystemAdmins(context.Context, int, int) ([]*types.User, int64, error) {
	return nil, 0, nil
}
func (r *dingTalkLoginUserRepo) RevokeSystemAdmin(context.Context, string, string) (*types.User, error) {
	return nil, nil
}
func (r *dingTalkLoginUserRepo) SearchUsers(context.Context, string, int) ([]*types.User, error) {
	return nil, nil
}

func newDingTalkLoginService(repo *dingTalkLoginUserRepo, tokens *stubAuthTokenRepo) *userService {
	return &userService{
		userRepo:  repo,
		tokenRepo: tokens,
	}
}

func TestLoginWithDingTalk_RequiresEmail(t *testing.T) {
	svc := newDingTalkLoginService(&dingTalkLoginUserRepo{usersByEmail: map[string]*types.User{}}, &stubAuthTokenRepo{tokens: map[string]*types.AuthToken{}})

	_, err := svc.LoginWithDingTalk(context.Background(), &types.OIDCUserInfo{Subject: "uni-1"}, types.TenantProvisioningTenantless)
	require.Error(t, err, "identity without email must be rejected before any account handling")

	_, err = svc.LoginWithDingTalk(context.Background(), nil, types.TenantProvisioningTenantless)
	require.Error(t, err)
}

// TestLoginWithDingTalk_MatchesExistingAccountByEmail: the DingTalk identity
// maps onto the pre-existing local account; no new row is created.
func TestLoginWithDingTalk_MatchesExistingAccountByEmail(t *testing.T) {
	existing := &types.User{ID: "user-1", Email: "zs@corp.example.com", Username: "zs", IsActive: true}
	repo := &dingTalkLoginUserRepo{usersByEmail: map[string]*types.User{"zs@corp.example.com": existing}}
	tokens := &stubAuthTokenRepo{tokens: map[string]*types.AuthToken{}}
	svc := newDingTalkLoginService(repo, tokens)

	resp, err := svc.LoginWithDingTalk(context.Background(), &types.OIDCUserInfo{
		Subject: "uni-1", Username: "张三", Email: "zs@corp.example.com",
	}, types.TenantProvisioningTenantless)
	require.NoError(t, err)
	require.True(t, resp.Success)
	assert.False(t, resp.IsNewUser)
	assert.Equal(t, "user-1", resp.User.ID)
	assert.Equal(t, "user-1", resp.User.ID, "must log into the pre-existing account")
	assert.NotEmpty(t, resp.Token)
	assert.NotEmpty(t, resp.RefreshToken)
	assert.Equal(t, 0, repo.createCalls, "existing account must not be duplicated")
}

// TestLoginWithDingTalk_AutoProvisionsNewUser: first login creates a local
// account with a random password and the OIDC-only login flag (the password
// is never shown to the user).
func TestLoginWithDingTalk_AutoProvisionsNewUser(t *testing.T) {
	repo := &dingTalkLoginUserRepo{usersByEmail: map[string]*types.User{}}
	tokens := &stubAuthTokenRepo{tokens: map[string]*types.AuthToken{}}
	svc := newDingTalkLoginService(repo, tokens)

	resp, err := svc.LoginWithDingTalk(context.Background(), &types.OIDCUserInfo{
		Subject: "uni-new", Username: "李四", Email: "lisi@corp.example.com",
	}, types.TenantProvisioningTenantless)
	require.NoError(t, err)
	require.True(t, resp.Success)
	assert.True(t, resp.IsNewUser)
	assert.Equal(t, 1, repo.createCalls)

	created := repo.usersByEmail["lisi@corp.example.com"]
	require.NotNil(t, created)
	assert.NotEmpty(t, created.PasswordHash, "random password must be hashed, not left empty")
	require.NotNil(t, created.Preferences.OidcOnlyLogin)
	assert.True(t, *created.Preferences.OidcOnlyLogin)
	assert.NotEmpty(t, resp.Token)
	assert.NotEmpty(t, resp.RefreshToken)
}

func TestLoginWithDingTalk_RejectsDisabledAccount(t *testing.T) {
	repo := &dingTalkLoginUserRepo{usersByEmail: map[string]*types.User{
		"zs@corp.example.com": {ID: "user-1", Email: "zs@corp.example.com", IsActive: false},
	}}
	svc := newDingTalkLoginService(repo, &stubAuthTokenRepo{tokens: map[string]*types.AuthToken{}})

	resp, err := svc.LoginWithDingTalk(context.Background(), &types.OIDCUserInfo{
		Subject: "uni-1", Email: "zs@corp.example.com",
	}, types.TenantProvisioningTenantless)
	require.NoError(t, err)
	require.False(t, resp.Success)
	assert.Contains(t, resp.Message, "disabled")
}

// TestLoginWithDingTalk_ConcurrentProvisioningRace: two concurrent first
// logins race past the existence check; the loser must reuse the winner's
// account instead of failing (design §5.3).
func TestLoginWithDingTalk_ConcurrentProvisioningRace(t *testing.T) {
	winner := &types.User{ID: "winner-1", Email: "ww@corp.example.com", Username: "ww", IsActive: true}
	repo := &dingTalkLoginUserRepo{
		usersByEmail:  map[string]*types.User{"ww@corp.example.com": winner},
		createUserErr: ErrUserEmailExists, // first CreateUser loses the unique-key race
	}
	tokens := &stubAuthTokenRepo{tokens: map[string]*types.AuthToken{}}
	svc := newDingTalkLoginService(repo, tokens)

	resp, err := svc.LoginWithDingTalk(context.Background(), &types.OIDCUserInfo{
		Subject: "uni-race", Username: "王五", Email: "ww@corp.example.com",
	}, types.TenantProvisioningTenantless)
	require.NoError(t, err)
	require.True(t, resp.Success)
	assert.False(t, resp.IsNewUser, "loser must reuse the winner's account")
	assert.Equal(t, "winner-1", resp.User.ID)
}
