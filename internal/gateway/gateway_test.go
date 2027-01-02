package gateway

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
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

type named struct{ Provider }

func (named) Info() Info { return Info{Code: "x"} }

func TestRegistryRefusesDuplicates(t *testing.T) {
	defer func() {
		if recover() == nil {
			t.Error("hai cổng trùng mã thì một cổng sẽ nhận nhầm tiền của cổng kia")
		}
	}()
	NewRegistry(named{}, named{})
}

func TestClientDoesNotFollowRedirects(t *testing.T) {
	n := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n++
		http.Redirect(w, r, "/khac", http.StatusTemporaryRedirect)
	}))
	defer srv.Close()
	res, err := Client(time.Second, nil).Get(srv.URL)
	if err != nil || res.StatusCode != 307 || n != 1 {
		t.Error(res, err, n)
	}
}
