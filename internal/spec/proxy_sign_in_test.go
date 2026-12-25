package spec

import (
	"testing"

	"github.com/royosherove/ajx/internal/util"
)

// What of a proxy's address is a sign-in; test_environment_verification.py has the same cases.
func TestNoteProxy(t *testing.T) {
	for _, c := range [][3]string{ // the address, a text, the text as it is recorded
		{"http://abe:4f9ac0de71", "at 4f9ac0de71", "at <redacted>"}, // the host was forgotten
		{"http://ada:8675309121", "at 8675309121", "at <redacted>"},
		{"http://ann:P@Zebra71/w@h:1", "host Zebra71", "host <redacted>"},
		{"http://ec2-user:Zq7made91@h", "/home/ec2-user/app", "/home/ec2-user/app"},
		{"http://ann:Zq7%5Emade%Up93@h", "at Zq7^made%Up93", "at <redacted>"},
		{"http://root@h:8080", "root on 8080", "root on 8080"},
		{"http://pa.corp:8081,http://pb:8081", "port 8081", "port 8081"},
		{" pc.corp:8082/ ", "port 8082 of pc.corp", "port 8082 of pc.corp"},
		{"http://[fe80::1]:3129", "port 3129", "port 3129"},
		{"::1:3130", "port 3130", "port 3130"},
	} {
		noteProxy("http_proxy", c[0])
		if got := util.Hide(c[1]); got != c[2] {
			t.Errorf("%s: %q, want %q", c[0], got, c[2])
		}
	}
}
