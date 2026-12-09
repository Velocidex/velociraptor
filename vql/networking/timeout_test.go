package networking_test

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"time"

	"github.com/Velocidex/ordereddict"
	"www.velocidex.com/golang/velociraptor/services"
	"www.velocidex.com/golang/velociraptor/vql/acl_managers"
	"www.velocidex.com/golang/velociraptor/vtesting/assert"
	"www.velocidex.com/golang/vfilter"
)

func (self *HTTPTestSuite) TestHTTPClientTimeout() {
	// "/silent" accepts the request and never answers, like a
	// listener that speaks another protocol.
	ts := httptest.NewServer(http.HandlerFunc(
		func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/silent" {
				select {
				case <-r.Context().Done():
				case <-time.After(10 * time.Second):
				}
				return
			}
			fmt.Fprint(w, "hello")
		}))
	defer ts.Close()

	builder := services.ScopeBuilder{
		Config:     self.ConfigObj,
		ACLManager: acl_managers.NullACLManager{},
		Env:        ordereddict.NewDict().Set("URL", ts.URL),
	}

	manager, err := services.GetRepositoryManager(self.ConfigObj)
	assert.NoError(self.T(), err)

	scope := manager.BuildScope(builder)
	defer scope.Close()

	run := func(query string) (vfilter.Row, time.Duration) {
		vql, err := vfilter.Parse(query)
		assert.NoError(self.T(), err)

		start := time.Now()
		rows := []vfilter.Row{}
		for row := range vql.Eval(self.Ctx, scope) {
			rows = append(rows, row)
		}
		assert.Equal(self.T(), 1, len(rows), query)
		return rows[0], time.Since(start)
	}

	// A silent server: the request fails after the timeout.
	row, elapsed := run(
		"SELECT Response, Content FROM http_client(url=URL + '/silent', timeout=0.5)")
	response, _ := scope.Associative(row, "Response")
	content, _ := scope.Associative(row, "Content")
	assert.Equal(self.T(), "500", fmt.Sprint(response))
	assert.True(self.T(), strings.Contains(fmt.Sprint(content), "deadline exceeded"),
		fmt.Sprint(content))
	assert.True(self.T(), elapsed < 5*time.Second, elapsed.String())

	// A server that answers in time is not affected.
	row, _ = run(
		"SELECT Response, Content FROM http_client(url=URL + '/', timeout=5)")
	response, _ = scope.Associative(row, "Response")
	content, _ = scope.Associative(row, "Content")
	assert.Equal(self.T(), "200", fmt.Sprint(response))
	assert.Equal(self.T(), "hello", fmt.Sprint(content))
}
