package runner

import "testing"

func TestTheFormOfASignIn(t *testing.T) {
	for text, want := range map[string]bool{
		`{"auth_mode": "api", "tokens": 4096}`:                             false,
		`{"auth_mode": "apikey", "OPENAI_API_KEY": "${KEY}"}`:              false,
		`{"auth_mode": "oauth", "tokens": {"refresh_token": "x"}}`:         false,
		`{"auth_mode": "chatgpt", "tokens": { }}`:                          false,
		`{"auth_mode": "apikey", "OPENAI_API_KEY": "x"}`:                   true,
		`{"auth_mode": "chatgpt", "tokens": {"access_token": "x"}}`:        true,
		`{"last_refresh": "x", "tokens": {"refresh_token": "x"}}`:          true,
		`{"auth_mode": "agentIdentity", "agent_identity": {"made": "up"}}`: true,
	} {
		if got := looksLikeSignIn([]byte(text)); got != want {
			t.Errorf("%s: %v", text, got)
		}
	}
}
