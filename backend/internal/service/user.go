package service

import (
	"time"

	"golang.org/x/crypto/bcrypt"
)

type User struct {
	ID                      int64
	Email                   string
	SignupIP                *string
	Username                string
	Notes                   string
	AvatarURL               string
	AvatarSource            string
	AvatarMIME              string
	AvatarByteSize          int
	AvatarSHA256            string
	PasswordHash            string
	Role                    string
	Balance                 float64
	GiftBalance             float64
	GiftBalanceExpiresAt    *time.Time
	RegistrationGiftBalance float64
	DailyCheckinBalance     float64
	DailyCheckinExpiresAt   *time.Time
	FrozenBalance           float64
	Concurrency             int
	Status                  string
	DisabledUntil           *time.Time
	AllowedGroups           []int64
	ObserverGroupIDs        []int64
	RestrictPublicGroups    bool
	// BannedGroupIDs contains groups this user cannot access. The ban is scoped
	// to the user and leaves access to other groups intact.
	BannedGroupIDs         []int64
	BannedGroupExpirations map[int64]time.Time
	TokenVersion           int64 // Incremented on password change to invalidate existing tokens
	// TokenVersionResolved indicates TokenVersion already contains the fingerprint-derived
	// value expected in JWT claims and refresh-token state.
	TokenVersionResolved bool
	SignupSource         string
	LastLoginAt          *time.Time
	LastActiveAt         *time.Time
	LastUsedAt           *time.Time
	CreatedAt            time.Time
	UpdatedAt            time.Time
	DeletedAt            *time.Time // 非 nil 表示用户已软删除

	// GroupRates 用户专属分组倍率配置
	// map[groupID]rateMultiplier
	GroupRates map[int64]float64

	// TOTP 双因素认证字段
	TotpSecretEncrypted *string    // AES-256-GCM 加密的 TOTP 密钥
	TotpEnabled         bool       // 是否启用 TOTP
	TotpEnabledAt       *time.Time // TOTP 启用时间

	// 余额不足通知
	BalanceNotifyEnabled       bool
	BalanceNotifyThresholdType string // "fixed" (default) | "percentage"
	BalanceNotifyThreshold     *float64
	BalanceNotifyExtraEmails   []NotifyEmailEntry
	TotalRecharged             float64

	// RPMLimit 用户级每分钟请求数上限（0 = 不限制）。仅在所用分组未设置 rpm_limit
	// 且该 (用户, 分组) 无 rpm_override 时作为全局兜底生效，计数键 rpm:u:{userID}:{min}。
	RPMLimit int

	// UserGroupRPMOverride 来自 auth cache snapshot 的 (user, group) RPM 覆盖值。
	// nil = 该 API Key 对应的 (user, group) 无 override；非 nil 时 checkRPM 直接使用，
	// 避免每请求查 DB。字段不持久化到数据库。
	UserGroupRPMOverride *int

	// UserGroupDeniedModels 来自 auth cache snapshot 的 (user, group) 禁用模型，
	// 即该 API Key 所属用户在 Key 分组内不能使用的模型。字段不持久化到 users 表。
	UserGroupDeniedModels []string

	APIKeys       []APIKey
	Subscriptions []UserSubscription
}

func (u *User) IsAdmin() bool {
	return u.Role == RoleAdmin
}

func (u *User) IsObserver() bool {
	return u.Role == RoleObserver
}

func (u *User) IsActive() bool {
	if u.Status == StatusActive {
		return true
	}
	return u.Status == StatusDisabled && u.DisabledUntil != nil && !time.Now().Before(*u.DisabledUntil)
}

// IsMigrated 报告用户是否已自助迁移到 CoveOne。
func (u *User) IsMigrated() bool {
	return u.Status == StatusMigrated
}

// CanBindGroup checks whether a user can bind to a given group.
// For standard groups:
//   - Public groups (non-exclusive): bindable by every user, unless the user has
//     RestrictPublicGroups set, in which case the group must be in AllowedGroups
//   - Exclusive groups: only users with the group in AllowedGroups can bind
func (u *User) CanBindGroup(groupID int64, isExclusive bool) bool {
	if u.IsGroupBanned(groupID) {
		return false
	}
	// 公开分组（非专属）：所有用户都可以绑定
	if !isExclusive && !u.RestrictPublicGroups {
		return true
	}
	// 专属分组，以及受限用户的公开分组：需要在 AllowedGroups 中
	for _, id := range u.AllowedGroups {
		if id == groupID {
			return true
		}
	}
	return false
}

// IsGroupBanned reports whether this user is blocked from a group.
func (u *User) IsGroupBanned(groupID int64) bool {
	if u == nil || groupID <= 0 {
		return false
	}
	for _, id := range u.BannedGroupIDs {
		if id == groupID {
			if until, ok := u.BannedGroupExpirations[groupID]; ok && !until.IsZero() && !time.Now().Before(until) {
				return false
			}
			return true
		}
	}
	return false
}

func (u *User) SetPassword(password string) error {
	hash, err := bcrypt.GenerateFromPassword([]byte(password), bcrypt.DefaultCost)
	if err != nil {
		return err
	}
	u.PasswordHash = string(hash)
	return nil
}

func (u *User) CheckPassword(password string) bool {
	return bcrypt.CompareHashAndPassword([]byte(u.PasswordHash), []byte(password)) == nil
}
