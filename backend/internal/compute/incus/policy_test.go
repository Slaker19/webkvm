package incus

import (
	"encoding/json"
	"errors"
	"testing"

	"github.com/lxc/incus/v7/shared/api"
	"webkvm/internal/compute"
	"webkvm/internal/models"
)

func boolp(b bool) *bool { return &b }

func TestAuthorizeSpec_NonAdmin(t *testing.T) {
	b := &IncusBackend{}
	op := models.MediaScope{}
	cases := map[string]struct {
		priv, nest *bool
		profiles   []string
		scope      models.MediaScope
		wantErr    bool
	}{
		"privileged":              {priv: boolp(true), scope: op, wantErr: true},
		"privileged false ok":     {priv: boolp(false), scope: op},
		"nesting no permission":   {nest: boolp(true), scope: op, wantErr: true},
		"nesting with permission": {nest: boolp(true), scope: models.MediaScope{CanNesting: true}},
		"default profile":         {profiles: []string{"default"}, scope: op},
		"other profile":           {profiles: []string{"default", "docker"}, scope: op, wantErr: true},
		"no profiles":             {scope: op},
		"admin anything":          {priv: boolp(true), nest: boolp(true), profiles: []string{"x"}, scope: models.MediaScope{Admin: true}},
	}
	for name, tc := range cases {
		err := b.authorizeSpec(tc.scope, tc.priv, tc.nest, tc.profiles)
		if (err != nil) != tc.wantErr {
			t.Errorf("%s: err = %v, wantErr %v", name, err, tc.wantErr)
		}
		if err != nil && !errors.Is(err, compute.ErrForbidden) {
			t.Errorf("%s: error does not wrap ErrForbidden: %v", name, err)
		}
	}
}

func TestAuthorizeSpec_AllowedProfilesSetting(t *testing.T) {
	b := &IncusBackend{}
	WithAllowedProfiles(func() []string { return []string{"default", "docker"} })(b)
	if err := b.authorizeSpec(models.MediaScope{}, nil, nil, []string{"docker"}); err != nil {
		t.Fatalf("listed profile rejected: %v", err)
	}
	if err := b.authorizeSpec(models.MediaScope{}, nil, nil, []string{"privileged-profile"}); err == nil {
		t.Fatal("unlisted profile accepted")
	}
}

func TestCreateDomain_NestingDefaultAndEnforcement(t *testing.T) {
	admin := models.MediaScope{Admin: true}
	operator := models.MediaScope{CanNesting: true}
	for _, tt := range []struct {
		name       string
		scope      models.MediaScope
		nesting    *bool
		privileged *bool
		profiles   []string
		want       string
	}{
		{name: "operator defaults off", want: "false"},
		{name: "admin defaults off", scope: admin, privileged: boolp(true), want: "false"},
		{name: "nesting permission defaults off", scope: operator, want: "false"},
		{name: "admin opt-in", scope: admin, nesting: boolp(true), want: "true"},
		{name: "authorized operator opt-in", scope: operator, nesting: boolp(true), want: "true"},
		{name: "explicit off", scope: admin, nesting: boolp(false), want: "false"},
		{name: "nesting without permission", nesting: boolp(true)},
		{name: "privileged without permission", privileged: boolp(true)},
		{name: "profile without permission", profiles: []string{"default", "evil"}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			fake := &clusterMock{instances: map[string]api.Instance{"web": inst("web", "container", "Stopped", "a")}}
			b := fake.start(t)
			_, err := b.CreateDomain(models.CreateVMRequest{
				Name: "web", Image: "images:alpine/3.20", Network: "br0",
				Scope: tt.scope, Nesting: tt.nesting, Privileged: tt.privileged, Profiles: tt.profiles,
			})
			posts := fake.calls("POST", "/1.0/instances")
			if tt.want == "" {
				if !errors.Is(err, compute.ErrForbidden) || len(posts) != 0 {
					t.Fatalf("got error %v and %d create requests, want ErrForbidden before posting", err, len(posts))
				}
				return
			}
			if err != nil || len(posts) != 1 {
				t.Fatalf("got error %v and %d create requests, want one successful create", err, len(posts))
			}
			var body api.InstancesPost
			if err := json.Unmarshal([]byte(posts[0].Body), &body); err != nil {
				t.Fatal(err)
			}
			if got := body.Config["security.nesting"]; got != tt.want {
				t.Errorf("security.nesting = %q, want %q", got, tt.want)
			}
			if tt.privileged != nil && body.Config["security.privileged"] != "true" {
				t.Error("admin's explicit privileged setting was dropped")
			}
		})
	}
}

func TestUpdateDomain_NonAdminCannotEscalate(t *testing.T) {
	b := &IncusBackend{}
	if _, err := b.UpdateDomain("web", models.UpdateVMRequest{Privileged: boolp(true)}); !errors.Is(err, compute.ErrForbidden) {
		t.Fatalf("privileged update: %v", err)
	}
	if _, err := b.UpdateDomain("web", models.UpdateVMRequest{Profiles: []string{"x"}}); !errors.Is(err, compute.ErrForbidden) {
		t.Fatalf("profiles update: %v", err)
	}
}
