package web

import "example.com/small/auth"

// Handler 处理登录请求，依赖 auth.FindUser。
func Handler(w string) {
	u, _ := auth.FindUser(w)
	_ = u.Name
	_ = auth.Login
}
