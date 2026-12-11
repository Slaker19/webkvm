package hainstall

import (
	"os"
	"reflect"
	"regexp"
	"sort"
	"strings"
	"testing"
)

func TestStandaloneInstallerPackageProfilesMatch(t *testing.T) {
	script, err := os.ReadFile("../../../scripts/install-ha-stack.sh")
	if err != nil {
		t.Fatal(err)
	}
	for _, family := range []string{FamilyApt, FamilyDnf, FamilyPacman} {
		t.Run(family, func(t *testing.T) {
			re := regexp.MustCompile(`(?m)^\s*` + family + `\) logical="([^"]+)" ;;$`)
			match := re.FindStringSubmatch(string(script))
			if len(match) != 2 || len(re.FindAllStringSubmatch(string(script), -1)) != 1 {
				t.Fatal("standalone installer package list missing or ambiguous")
			}
			got := strings.Fields(match[1])
			if family == FamilyApt {
				companion := `(?s)if \[ "\$\(resolve_pkg resource-agents\)" = resource-agents-base \]; then\s*logical="\$logical resource-agents-extra"\s*fi`
				if !regexp.MustCompile(companion).Match(script) {
					t.Fatal("standalone installer resource-agents companion missing")
				}
				got = append(got, "resource-agents-extra")
				for name, alternatives := range packageAlternatives {
					re := regexp.MustCompile(`(?m)^\s*` + regexp.QuoteMeta(name) + `\) \[ "\$PM" = apt \] && alts="([^"]+)" \|\| alts="\$1" ;;$`)
					match := re.FindStringSubmatch(string(script))
					if len(match) != 2 || !reflect.DeepEqual(strings.Fields(match[1]), alternatives) {
						t.Errorf("%s alternatives differ from Go profile", name)
					}
				}
			}
			var want []string
			for _, spec := range profile(family, false) {
				want = append(want, spec.Logical)
			}
			sort.Strings(got)
			sort.Strings(want)
			if !reflect.DeepEqual(got, want) {
				t.Fatalf("standalone = %v; Go profile = %v", got, want)
			}
		})
	}
}
