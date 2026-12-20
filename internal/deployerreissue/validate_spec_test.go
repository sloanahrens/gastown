package deployerreissue

import (
	"crypto/rand"
	"encoding/base64"
	"testing"
	"time"

	"gopkg.in/yaml.v3"

	"github.com/steveyegge/gastown/internal/deployercred"
)

func TestValidateSpec(t *testing.T) {
	t.Parallel()
	apply, ops, policy, hook := deployercred.IdentityApply, deployercred.IdentityOps, deployercred.IdentityPolicy, deployercred.IdentityHook
	limit, err := deployercred.MaxLifetime(apply)
	if err != nil {
		t.Fatal(err)
	}
	rows := []struct {
		name        string
		id, checkID deployercred.Identity
		lifetime    time.Duration
		edit        func(*csrObject)
		want        Request
		wantErr     string
	}{
		{name: "apply accepted", id: apply, checkID: apply, lifetime: 30 * 24 * time.Hour, want: Request{Name: apply, Organization: "gt-deployers", Days: 30}},
		{name: "policy identity accepted", id: policy, checkID: policy, lifetime: 24 * time.Hour, want: Request{Name: policy, Organization: "gt-deployers", Days: 1}},
		{name: "ops checked against apply request", id: apply, checkID: ops, lifetime: 30 * 24 * time.Hour, wantErr: "the subject is not exactly CN=gt-deployer-ops, O=gt-deployers"},
		{name: "wrong signer", id: apply, checkID: apply, lifetime: 30 * 24 * time.Hour, edit: func(o *csrObject) { o.Spec.SignerName = "example.com/other" }, wantErr: "signer is not kubernetes.io/kube-apiserver-client"},
		{name: "extra usage", id: apply, checkID: apply, lifetime: 30 * 24 * time.Hour, edit: func(o *csrObject) { o.Spec.Usages = append(o.Spec.Usages, "digital signature") }, wantErr: "usages are not exactly client auth"},
		{name: "over maximum lifetime", id: apply, checkID: apply, lifetime: 30 * 24 * time.Hour, edit: func(o *csrObject) { o.Spec.ExpirationSeconds++ }, wantErr: "lifetime is not between one hour and " + limit.String()},
		{name: "embedded request not PEM", id: apply, checkID: apply, lifetime: 30 * 24 * time.Hour, edit: func(o *csrObject) { o.Spec.Request = base64.StdEncoding.EncodeToString([]byte("not a pem")) }, wantErr: "the embedded request is not a base64 PEM certificate request"},
		{name: "hook identity", id: apply, checkID: hook, lifetime: 30 * 24 * time.Hour, wantErr: "gt-deployer-hook is not a reissue identity"},
	}
	for _, r := range rows {
		t.Run(r.name, func(t *testing.T) {
			t.Parallel()
			_, raw, err := deployercred.NewRequest(r.id, r.lifetime, rand.Reader)
			var obj csrObject
			if err == nil {
				err = yaml.Unmarshal(raw, &obj)
			}
			if err != nil {
				t.Fatal(err)
			}
			if r.edit != nil {
				r.edit(&obj)
			}
			got, err := ValidateSpec(r.checkID, obj.Spec.SignerName, obj.Spec.Usages, obj.Spec.ExpirationSeconds, obj.Spec.Request)
			if r.wantErr != "" && (err == nil || err.Error() != r.wantErr) {
				t.Fatalf("ValidateSpec(%s) error = %v, want %q", r.name, err, r.wantErr)
			}
			if r.wantErr == "" && (err != nil || got != r.want) {
				t.Fatalf("ValidateSpec(%s) = %+v, %v; want %+v", r.name, got, err, r.want)
			}
		})
	}
}
