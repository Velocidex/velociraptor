package networking_test

import (
	"fmt"
	"net/http"
	"net/http/httptest"

	"github.com/Velocidex/ordereddict"
	"www.velocidex.com/golang/velociraptor/json"
	"www.velocidex.com/golang/velociraptor/services"
	"www.velocidex.com/golang/velociraptor/vql/acl_managers"
	"www.velocidex.com/golang/velociraptor/vtesting/assert"
	"www.velocidex.com/golang/velociraptor/vtesting/goldie"
	"www.velocidex.com/golang/vfilter"
)

func (self *HTTPTestSuite) TestHTTPClientRedirects() {
	ts := httptest.NewServer(http.HandlerFunc(
		func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/":
				http.Redirect(w, r, "/target", http.StatusFound)
			case "/target":
				fmt.Fprint(w, "redirect target")
			default:
				http.NotFound(w, r)
			}
		}))
	defer ts.Close()

	builder := services.ScopeBuilder{
		Config:     self.ConfigObj,
		ACLManager: acl_managers.NullACLManager{},
		Env:        ordereddict.NewDict().Set("URL", ts.URL+"/"),
	}

	manager, err := services.GetRepositoryManager(self.ConfigObj)
	assert.NoError(self.T(), err)

	scope := manager.BuildScope(builder)
	defer scope.Close()

	golden := ordereddict.NewDict()
	for _, tc := range []struct {
		name     string
		query    string
		response int
		location string
	}{
		{"Follows redirects by default",
			"SELECT Response, Headers, Content FROM http_client(url=URL)",
			http.StatusOK, ""},

		{"disable_redirects returns the first response",
			"SELECT Response, Headers, Content FROM http_client(url=URL, disable_redirects=TRUE)",
			http.StatusFound, "/target"},

		// Clients are cached per host: the no-redirect client must
		// not be reused for a later default request.
		{"Default after disable_redirects still follows",
			"SELECT Response, Headers, Content FROM http_client(url=URL)",
			http.StatusOK, ""},
	} {
		vql, err := vfilter.Parse(tc.query)
		assert.NoError(self.T(), err)

		rows := []vfilter.Row{}
		for row := range vql.Eval(self.Ctx, scope) {
			rows = append(rows, row)
		}

		assert.Equal(self.T(), 1, len(rows), tc.name)
		response, _ := scope.Associative(rows[0], "Response")
		assert.Equal(self.T(), fmt.Sprint(tc.response), fmt.Sprint(response), tc.name)

		// Headers is the raw http.Header; the Date header varies, so
		// only the Location header goes into the fixture.
		headers_any, _ := scope.Associative(rows[0], "Headers")
		headers, ok := headers_any.(http.Header)
		assert.True(self.T(), ok, tc.name)
		assert.Equal(self.T(), tc.location, headers.Get("Location"), tc.name)

		content, _ := scope.Associative(rows[0], "Content")
		golden.Set(tc.name, ordereddict.NewDict().
			Set("Response", response).
			Set("Location", headers.Get("Location")).
			Set("Content", content))
	}

	goldie.Assert(self.T(), "TestHTTPClientRedirects",
		json.MustMarshalIndent(golden))
}
