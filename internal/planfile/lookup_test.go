package planfile

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/google/uuid"

	emma "github.com/emma-community/emma-go-sdk-v3"
)

// TestPriceLines turns the machine's template into price lines: its
// values but the placeholders, a member's link to its line as a parent, a
// link to an instance as an instance parent, a quantity above one.
func TestPriceLines(t *testing.T) {
	f, top := recorded(t, "prerequisite-resolution-vm.json")
	top.Prerequisites = nil
	if err := f.AddTopology(top); err != nil {
		t.Fatal(err)
	}
	if f.RootID() != rootID {
		t.Fatalf("root %s", f.RootID())
	}
	instance := "00000000-0000-4000-8000-0000000007f0"
	f.Products[1].Links = append(f.Products[1].Links, Link{Side: "TO", CounterpartProductInstanceID: instance})
	f.Products[1].Quantity = 2
	lines := f.PriceLines()
	if len(lines) != 2 || lines[0].EphemeralId != rootID || lines[0].ProductKey != "virtual-machine" || lines[1].ProductKey != "volume" {
		t.Fatalf("lines %+v", lines)
	}
	b, _ := json.Marshal(lines)
	if strings.Contains(string(b), "<required") {
		t.Errorf("a placeholder is priced: %s", b)
	}
	parents := *lines[1].Parents
	if len(parents) != 2 || *parents[0].ParentEphemeralId != rootID || parents[1].ParentProductInstanceId.String() != instance {
		t.Errorf("parents %s", b)
	}
	if lines[0].Parents != nil || lines[1].Quantity == nil || *lines[1].Quantity != 2 {
		t.Errorf("lines %s", b)
	}
}

// TestFillOffer fills or offers an attribute on every line where it is a
// placeholder, and reads the product line's values.
func TestFillOffer(t *testing.T) {
	newFile := func() *File {
		f := Template(TemplateInput{Product: fixture[emma.ProductDetail](t, "product-vm.json"), Name: "web", ID: uuid.New()})
		f.Products = append(f.Products, Line{ProductKey: "volume", Attributes: Attrs{{"providerAccountId", "<required: string>"}}})
		f.meta = append(f.meta, lineMeta{id: uuid.New(), detail: fixture[emma.ProductDetail](t, "product-volume.json"), filled: map[string]string{}})
		return f
	}
	f := newFile()
	if !f.Unanswered("providerAccountId") || f.Unanswered("nosuch") || f.Unanswered("name") {
		t.Error("Unanswered")
	}
	if v, ok := f.Value("name"); !ok || v != "web" {
		t.Errorf("name %v", v)
	}
	if _, ok := f.Value("providerAccountId"); ok {
		t.Error("a placeholder is a value")
	}
	f.Fill("providerAccountId", "acc-1", "the lookup")
	for _, l := range f.Products {
		if !l.Attributes.has("providerAccountId") {
			continue
		}
		for _, at := range l.Attributes {
			if at.Key == "providerAccountId" && at.Value != "acc-1" {
				t.Errorf("%s: %v", l.ProductKey, at.Value)
			}
		}
	}
	b, err := f.Commented()
	if err != nil || !strings.Contains(string(b), "providerAccountId: acc-1 # string, required; from the lookup") {
		t.Errorf("%v\n%s", err, b)
	}

	f = newFile()
	f.Offer("providerAccountId", []string{"acc-1", "acc-2"})
	if f.Unanswered("providerAccountId") {
		t.Error("an offered placeholder is unanswered")
	}
	b, err = f.Commented()
	want := "providerAccountId: '<required: string, one of acc-1|acc-2>' # string, required, one of acc-1|acc-2"
	if err != nil || strings.Count(string(b), want) != 2 {
		t.Errorf("%v\n%s", err, b)
	}
}

func TestHasAttribute(t *testing.T) {
	p := fixture[emma.ProductDetail](t, "product-vm.json")
	if !HasAttribute(p, "cpuType") || HasAttribute(p, "nosuch") {
		t.Error("HasAttribute")
	}
	if got := strings.Join(PermittedValues(p, "cpuType"), ","); got != "SHARED,STANDARD,HPC" {
		t.Errorf("cpuType %s", got)
	}
	if PermittedValues(p, "nosuch") != nil {
		t.Error("nosuch has values")
	}
}
