package auth

// User 是账号。
type User struct {
	Name string
}

// FindUser 按名字查账号。
func FindUser(name string) (*User, error) {
	return &User{Name: name}, nil
}
