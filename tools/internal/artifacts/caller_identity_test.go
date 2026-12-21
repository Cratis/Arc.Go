// Copyright (c) Cratis. All rights reserved.
// Licensed under the MIT license. See LICENSE file in the project root for full license information.

package artifacts

import (
	"strings"
	"testing"
)

const callerIdentitySource = `import "github.com/cratis/arc.go/queries"
//arc:readmodel
type Row struct { Id int32 }
type Filter struct {
	Search string
	Owner string ` + "`query:\"callerIdentity=id\"`" + `
	Who string ` + "`query:\"callerIdentity=userName\"`" + `
}
//arc:query path=/api/rows
func (Row) Mine(Filter) (queries.Page[Row], error) { return queries.Page[Row]{}, nil }
`

func TestCallerIdentityArgumentsAreAbsentFromEveryGeneratedArtifact(t *testing.T) {
	graph, err := contractGraph(t, callerIdentitySource, contractProfile(), false)
	if err != nil {
		t.Fatal(err)
	}
	outputs, err := renderArtifacts(t.TempDir(), contractProfile(), graph)
	if err != nil {
		t.Fatal(err)
	}
	document, err := renderOpenAPI(graph)
	if err != nil {
		t.Fatal(err)
	}
	texts := []string{string(document.bytes())}
	for _, output := range outputs {
		texts = append(texts, string(output.Content))
	}
	sawSearch := false
	for _, text := range texts {
		lower := strings.ToLower(text)
		if strings.Contains(lower, "\"owner\"") || strings.Contains(lower, "owner:") || strings.Contains(lower, "owner?") || strings.Contains(lower, "calleridentity") || strings.Contains(lower, "who:") {
			t.Fatal("a caller identity argument leaked into a generated artifact:\n" + text)
		}
		sawSearch = sawSearch || strings.Contains(lower, "search")
	}
	if !sawSearch {
		t.Fatal("the ordinary argument disappeared from every artifact")
	}
}

func TestMisspelledOrMistypedCallerIdentityFailsGenerationInsteadOfBecomingOrdinary(t *testing.T) {
	for name, field := range map[string]string{
		"miscased marker": "Owner string `query:\"CallerIdentity=id\"`",
		"unknown part":    "Owner string `query:\"callerIdentity=sub\"`",
		"not a string":    "Owner int32 `query:\"callerIdentity=id\"`",
		"with default":    "Owner string `query:\"callerIdentity=id,default=x\"`",
	} {
		t.Run(name, func(t *testing.T) {
			source := strings.Replace(callerIdentitySource, "\tOwner string `query:\"callerIdentity=id\"`", "\t"+field, 1)
			if _, err := contractGraph(t, source, contractProfile(), false); err == nil || !strings.Contains(strings.ToLower(err.Error()), "owner") {
				t.Fatalf("generation must fail naming Owner, got %v", err)
			}
		})
	}
}

func TestGenerationRejectsRepeatedQueryTags(t *testing.T) {
	for name, field := range map[string]string{
		"caller identity in the second tag":   "Owner string `json:\"owner\" query:\"\" query:\"callerIdentity=id\"`",
		"caller identity in the first tag":    "Owner string `query:\"callerIdentity=id\" query:\"\"`",
		"no caller identity":                  "Owner string `query:\"\" query:\"default=x\"`",
		"hidden nested field":                 "Hidden struct{ Owner string `query:\"\" query:\"callerIdentity=id\"` } `json:\"-\"`",
		"unquoted value before the query tag": "Owner string `json:owner query:\"callerIdentity=id\"`",
		"comma-joined query key":              "Owner string `json:\"owner\",query:\"callerIdentity=id\"`",
		"capitalised query key":               "Owner string `json:\"owner\" Query:\"callerIdentity=id\"`",
		"unterminated query value":            "Owner string `json:\"owner\" query:\"callerIdentity=id`",
	} {
		t.Run(name, func(t *testing.T) {
			source := strings.Replace(callerIdentitySource, "\tOwner string `query:\"callerIdentity=id\"`", "\t"+field, 1)
			if _, err := contractGraph(t, source, contractProfile(), false); err == nil || !strings.Contains(strings.ToLower(err.Error()), "owner") {
				t.Fatalf("generation must fail naming Owner, got %v", err)
			}
		})
	}
}

func TestCallerIdentityGenerationRefusesCollisionsAndStrayMarkersNamingTheParameter(t *testing.T) {
	const owner = "\tOwner string `query:\"callerIdentity=id\"`"
	for name, tc := range map[string]struct{ replace, want string }{
		"host key under the wire name":   {"\tOwner string `json:\"pageSize\" query:\"callerIdentity=id\"`", "pagesize"},
		"host key under the declared":    {"\tTenantID string `json:\"x\" query:\"callerIdentity=id\"`", "tenantid"},
		"ordinary parameter same name":   {owner + "\n\tOther string `json:\"OWNER\"`", "owner"},
		"declared twice":                 {owner + "\n\tOwner2 string `json:\"OWNER\" query:\"callerIdentity=userName\"`", "owner"},
		"marker on a hidden member":      {"\tHidden string `json:\"-\" query:\"callerIdentity=id\"`", "hidden"},
		"marker on an unexported member": {"\thidden string `query:\"callerIdentity=id\"`", "hidden"},
		"marker on a nested member":      {"\tInner struct{ Deep string `query:\"callerIdentity=id\"` }", "deep"},
		"marker in a slice of structs":   {"\tInner []struct{ Deep string `query:\"callerIdentity=id\"` }", "deep"},
	} {
		t.Run(name, func(t *testing.T) {
			source := strings.Replace(callerIdentitySource, "\tOwner string `query:\"callerIdentity=id\"`", tc.replace, 1)
			if _, err := contractGraph(t, source, contractProfile(), false); err == nil || !strings.Contains(strings.ToLower(err.Error()), tc.want) {
				t.Fatalf("generation must fail naming %q, got %v", tc.want, err)
			}
		})
	}
}

func TestGenerationOfArgumentsWithoutACallerIdentityMarkerIsUnchangedByTheStricterChecks(t *testing.T) {
	source := strings.Replace(callerIdentitySource, "\tOwner string `query:\"callerIdentity=id\"`\n\tWho string `query:\"callerIdentity=userName\"`", "\tTenantID string\n\tRehearsal string\n\thidden string `query:\"default=x\"`", 1)
	if _, err := contractGraph(t, source, contractProfile(), false); err != nil {
		t.Fatal(err)
	}
}

func TestCallerIdentityGenerationReviewDeclarations(t *testing.T) {
	const owner = "\tOwner string `query:\"callerIdentity=id\"`"
	for name, tc := range map[string]struct {
		replace string
		decls   string
		want    string // empty means generation must succeed
	}{
		"hidden self-referencing slice terminates": {replace: "\tHidden Loop `json:\"-\"`", decls: "type Loop []Loop\n", want: ""},
		"marker inside a hidden named slice":       {replace: "\tHidden Marked `json:\"-\"`", decls: "type Marked []MarkedItem\ntype MarkedItem struct { Items Marked; Deep string `query:\"callerIdentity=id\"` }\n", want: "deep"},
		"marker word inside a default value":       {replace: "\tNote string `query:\"default=callerIdentity\"`", want: ""},
		"marker word as a JSON name":               {replace: "\tOwner string `json:\"callerIdentity\"`", want: ""},
		"query key swallowed by another tag":       {replace: "\tOwner string `json:\"owner\" note:\"x query:\"callerIdentity=id\"`", want: "owner"},
		"pointer embedding on the path":            {replace: "\t*Shared", decls: "type Shared struct { Owner string `query:\"callerIdentity=id\"` }\n", want: "owner"},
		"same Go name on two embedded paths":       {replace: "\tEA\n\tEB", decls: "type EA struct { Owner string `json:\"ownerA\" query:\"callerIdentity=id\"` }\ntype EB struct { Owner string `json:\"ownerB\" query:\"callerIdentity=id\"` }\n", want: "owner"},
	} {
		t.Run(name, func(t *testing.T) {
			source := strings.Replace(callerIdentitySource, owner, tc.replace, 1)
			source = strings.Replace(source, "type Filter struct", tc.decls+"type Filter struct", 1)
			_, err := contractGraph(t, source, contractProfile(), false)
			if tc.want == "" && err != nil || tc.want != "" && (err == nil || !strings.Contains(strings.ToLower(err.Error()), tc.want)) {
				t.Fatalf("want %q, got %v", tc.want, err)
			}
		})
	}
}

func TestHiddenSelfReferencingMapKeyTerminatesGeneration(t *testing.T) {
	source := strings.Replace(callerIdentitySource, "\tOwner string `query:\"callerIdentity=id\"`", "\tHidden MapLoop `json:\"-\"`", 1)
	source = strings.Replace(source, "type Filter struct", "type MapLoop map[*MapLoop]string\ntype Filter struct", 1)
	if _, err := contractGraph(t, source, contractProfile(), false); err != nil {
		t.Fatal(err)
	}
}
