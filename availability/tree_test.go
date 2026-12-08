package availability_test

import (
	"errors"
	"strings"
	"testing"

	"github.com/cratis/arc.go/availability"
)

func part(name, module, feature, slice string) availability.Part {
	return availability.Part{Name: name, Kind: availability.Command, Module: module, Feature: feature, Slice: slice}
}

func TestTreeNestsModuleFeatureSubFeatureSliceAndPart(t *testing.T) {
	tree, err := availability.RenderTree([]availability.Part{
		part("Fleet.Commercial.Packages.Registering.RegisterPackage", "Fleet", "Commercial.Packages", "Registering"),
		part("Fleet.Commercial.Packages.Listing.Package", "Fleet", "Commercial.Packages", "Listing"),
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"export const availability = {",
		"    Fleet: {",
		"        Commercial: {\n            Packages: {",
		"RegisterPackage: 'Fleet.Commercial.Packages.Registering.RegisterPackage'",
		"} as const;",
	} {
		if !strings.Contains(tree, want) {
			t.Fatalf("missing %q in\n%s", want, tree)
		}
	}
	if strings.Index(tree, "Listing") > strings.Index(tree, "Registering") {
		t.Fatal("levels are not ordered by name")
	}
}

func TestTreeOfNothingIsAnEmptyObject(t *testing.T) {
	tree, err := availability.RenderTree(nil)
	if err != nil || !strings.Contains(tree, "export const availability = {} as const;") {
		t.Fatal(tree, err)
	}
}

func TestTreeRefusesANameThatIsAMemberOfEveryNode(t *testing.T) {
	_, err := availability.RenderTree([]availability.Part{part("A.reason.Dock", "A", "reason", "X")})
	if !errors.Is(err, availability.ErrTree) || !strings.Contains(err.Error(), "'A.reason'") {
		t.Fatal(err)
	}
}

func TestTreeRefusesAPartAndALevelThatShareAName(t *testing.T) {
	_, err := availability.RenderTree([]availability.Part{part("A.Dock", "A", "", ""), part("A.X.Open", "A", "Dock", "")})
	if !errors.Is(err, availability.ErrTree) || !strings.Contains(err.Error(), "both a part") {
		t.Fatal(err)
	}
}

func TestSliceLocationSplitsANamespaceIntoModuleFeatureAndSlice(t *testing.T) {
	cases := []struct {
		segments            []string
		module, feature, to string
	}{
		{nil, "", "", ""},
		{[]string{"Docking"}, "", "", "Docking"},
		{[]string{"Vessels", "Docking"}, "", "Vessels", "Docking"},
		{[]string{"Fleet", "Commercial", "Packages", "Registering"}, "Fleet", "Commercial.Packages", "Registering"},
	}
	for _, c := range cases {
		module, feature, slice := availability.SliceLocation(c.segments)
		if module != c.module || feature != c.feature || slice != c.to {
			t.Fatal(c.segments, module, feature, slice)
		}
	}
}
