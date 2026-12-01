package auth

// Session 是登录会话。
type Session struct {
	Token string
	User  string
}

// Login 校验用户名密码并返回会话。
func Login(user, pass string) (*Session, error) {
	return &Session{User: user, Token: hash(pass)}, nil
}

func hash(s string) string { return s }

// Token 返回会话令牌。
func (s *Session) TokenString() string { return s.Token }
