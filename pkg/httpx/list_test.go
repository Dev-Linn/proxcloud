package httpx

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// List answers the page ?limit= and ?offset= ask for, says which page it is, and counts every row in total. Without
// a limit it answers every row.
func TestListPagesByLimitAndOffset(t *testing.T) {
	many := make([]int, 60)
	for query, want := range map[string]string{
		"":                   `{"data":[1,2,3,4,5],"paging":{"limit":50,"offset":0,"total":5}}`,
		"?limit=0":           `{"data":[1,2,3,4,5],"paging":{"limit":50,"offset":0,"total":5}}`,
		"?limit=2":           `{"data":[1,2],"paging":{"limit":2,"offset":0,"total":5}}`,
		"?limit=2&offset=2":  `{"data":[3,4],"paging":{"limit":2,"offset":2,"total":5}}`,
		"?limit=2&offset=4":  `{"data":[5],"paging":{"limit":2,"offset":4,"total":5}}`,
		"?limit=2&offset=99": `{"data":[],"paging":{"limit":2,"offset":99,"total":5}}`,
		"?offset=3":          `{"data":[4,5],"paging":{"limit":50,"offset":3,"total":5}}`,
		"?limit=x":           `{"errors":{"code":400,"message":"invalid \"limit\": x"}}`,
		"?offset=-1":         `{"errors":{"code":400,"message":"invalid \"offset\": -1"}}`,
	} {
		w := httptest.NewRecorder()
		List(w, httptest.NewRequest(http.MethodGet, "/x"+query, nil), []int{1, 2, 3, 4, 5})
		if got := strings.TrimSpace(w.Body.String()); got != want {
			t.Errorf("%q: %s, want %s", query, got, want)
		}
	}
	w := httptest.NewRecorder()
	List(w, httptest.NewRequest(http.MethodGet, "/x", nil), many)
	if got := w.Body.String(); !strings.Contains(got, `"paging":{"limit":60,"offset":0,"total":60}`) || strings.Count(got, ",0") != 59 {
		t.Errorf("60 rows without a limit: %s", got)
	}
}
