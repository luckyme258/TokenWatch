package main

import "example.com/small/auth"

func main() {
	s, err := auth.Login("u", "p")
	if err != nil {
		return
	}
	_ = s.TokenString()
	_, _ = auth.FindUser("u")
}
