package gateway

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
)

func TestConfigNeverPrints(t *testing.T) {
	c := NewConfig(map[string]string{"k": "sieu-bi-mat"})
	js, _ := json.Marshal(struct{ C Config }{c})
	out := fmt.Sprintf("%v %+v %#v %s %q %v", c, c, c, c, c, struct{ C Config }{c}) + string(js)
	if strings.Contains(out, "sieu-bi-mat") {
		t.Fatal(out)
	}
}

func TestSplitConfig(t *testing.T) {
	i := Info{Code: "x", Fields: []Field{{Key: "id", Required: true}, {Key: "key", Secret: true, Required: true}, {Key: "url", Default: "d"}}}
	set, sec, err := i.SplitConfig(map[string]string{"id": " a ", "key": "s"}, nil)
	if err != nil || set["id"] != "a" || set["url"] != "d" || sec["key"] != "s" || len(set) != 2 || len(sec) != 1 {
		t.Fatal(set, sec, err)
	}
	for _, in := range []map[string]string{{"id": "a"}, {"id": "a", "key": "s", "la": "x"}} {
		if _, _, err := i.SplitConfig(in, nil); err == nil {
			t.Errorf("chấp nhận %v", in)
		}
	}
}
