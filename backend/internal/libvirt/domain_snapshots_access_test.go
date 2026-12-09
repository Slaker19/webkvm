package libvirt

import (
	"errors"
	"strings"
	"testing"

	"webkvm/internal/models"
)

func TestVerifySnapshotAccessPolicy(t *testing.T) {
	const policy = `<meta xmlns="https://webvm.local/ns"><owner>current</owner><groups><group>team</group></groups><tags><tag>prod</tag></tags><template>true</template><shared>true</shared></meta>`
	const domain = `<domain type="kvm"><metadata>` + policy + `</metadata></domain>`
	current := models.VMMeta{OwnerID: "current", Groups: []string{"team"}, Tags: []string{"prod"}, Template: true, Shared: true}
	for _, tc := range []struct {
		name, config string
		want         error
	}{
		{"matching", domain, nil},
		{"different owner", strings.Replace(domain, "<owner>current</owner>", "<owner>former</owner>", 1), ErrSnapshotAccessPolicy},
		{"different group", strings.Replace(domain, "<group>team</group>", "<group>old</group>", 1), ErrSnapshotAccessPolicy},
		{"different tag", strings.Replace(domain, "<tag>prod</tag>", "<tag>old</tag>", 1), ErrSnapshotAccessPolicy},
		{"different sharing", strings.Replace(domain, "<shared>true</shared>", "<shared>false</shared>", 1), ErrSnapshotAccessPolicy},
		{"different template flag", strings.Replace(domain, "<template>true</template>", "<template>false</template>", 1), ErrSnapshotAccessPolicy},
		{"different inactive definition", domain + `<inactiveDomain type="kvm"><metadata><meta xmlns="https://webvm.local/ns"><owner>former</owner></meta></metadata></inactiveDomain>`, ErrSnapshotAccessPolicy},
		{"metadata absent", `<domain type="kvm"/>`, ErrSnapshotAccessPolicy},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if err := verifySnapshotAccessPolicy("<domainsnapshot>"+tc.config+"</domainsnapshot>", current); !errors.Is(err, tc.want) {
				t.Fatalf("verification = %v, want %v", err, tc.want)
			}
		})
	}
	if err := verifySnapshotAccessPolicy(`<domainsnapshot><domain><uuid>id</uuid></domain></domainsnapshot>`, models.VMMeta{}); err == nil {
		t.Fatal("accepted a snapshot without saved configuration")
	}
}
