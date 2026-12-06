package forgejoresync

import (
	"errors"
	"strings"
	"testing"
)

const forgejoAPI = "http://forgejo:3000/api/v1"

func TestCheckForgejoRemoteOriginAccepts(t *testing.T) {
	tests := []struct {
		name, remote string
		allowed      []string
	}{
		{"same origin", "http://forgejo:3000/acme/gastown.git", []string{forgejoAPI}},
		{"host case differs", "http://Forgejo:3000/acme/gastown.git", []string{forgejoAPI}},
		{"path differs", "http://forgejo:3000/other/repo.git", []string{forgejoAPI}},
		{"second allowed matches", "http://forgejo:3000/acme", []string{"https://other.test", forgejoAPI}},
		{"unparseable allowed is skipped", "http://forgejo:3000/acme", []string{"://bad", forgejoAPI}},
	}
	for _, tc := range tests {
		if err := checkForgejoRemoteOrigin(tc.remote, tc.allowed...); err != nil {
			t.Errorf("%s: checkForgejoRemoteOrigin(%q) = %v, want nil", tc.name, tc.remote, err)
		}
	}
}

func TestCheckForgejoRemoteOriginRefuses(t *testing.T) {
	tests := []struct {
		name, remote string
		allowed      []string
		want         error
	}{
		{"unparseable remote", "http://[::1", []string{forgejoAPI}, errRemoteNotURL},
		{"no host", "https:///acme/gastown.git", []string{forgejoAPI}, errRemoteNoHost},
		{"empty allowed list", "http://forgejo:3000/acme", nil, errNoAPIOrigin},
		{"no allowed url parses", "http://forgejo:3000/acme", []string{"://bad", ""}, errNoAPIOrigin},
		{"another host", "http://127.0.0.1:3000/acme", []string{forgejoAPI}, errRemoteNotAPIOrigin},
		{"another port", "http://forgejo:3001/acme", []string{forgejoAPI}, errRemoteNotAPIOrigin},
		{"another scheme", "https://forgejo:3000/acme", []string{forgejoAPI}, errRemoteNotAPIOrigin},
	}
	for _, tc := range tests {
		err := checkForgejoRemoteOrigin(tc.remote, tc.allowed...)
		if !errors.Is(err, tc.want) || !strings.Contains(err.Error(), "--forgejo-url") {
			t.Errorf("%s: checkForgejoRemoteOrigin(%q) = %v, want %v naming --forgejo-url", tc.name, tc.remote, err, tc.want)
		}
	}
}

func TestCheckForgejoRemoteOriginNeverEchoesUserInfo(t *testing.T) {
	for _, remote := range []string{
		"http://admin:s3cr3t-pw@[::1/acme/private-repo.git?token=q-tok",
		"https://admin:s3cr3t-pw@/acme/private-repo.git?token=q-tok",
		"https://admin:s3cr3t-pw@127.0.0.1:3000/acme/private-repo.git?token=q-tok",
	} {
		err := checkForgejoRemoteOrigin(remote, forgejoAPI)
		if err == nil {
			t.Fatalf("checkForgejoRemoteOrigin(%q) = nil, want a refusal", remote)
		}
		for _, secret := range []string{"admin", "s3cr3t-pw", "private-repo", "q-tok"} {
			if strings.Contains(err.Error(), secret) {
				t.Errorf("error %q echoes %q from the remote", err, secret)
			}
		}
	}
}
