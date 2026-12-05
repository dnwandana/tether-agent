package provider

import (
	"errors"
	"fmt"
	"net/http"
	"strings"
)

// CheckRedirect is the redirect rule of the provider clients. It refuses a redirect to a host
// other than the host of the first request, and a redirect from https to http. Go net/http
// copies a custom header such as x-api-key on a redirect to another host, and keeps
// Authorization on a redirect from https to http. It keeps the default limit of 10 redirects.
func CheckRedirect(req *http.Request, via []*http.Request) error {
	if len(via) >= 10 {
		return errors.New("stopped after 10 redirects")
	}
	first := via[0]
	if !strings.EqualFold(req.URL.Host, first.URL.Host) ||
		(first.URL.Scheme == "https" && req.URL.Scheme != "https") {
		return fmt.Errorf("provider: a redirect to %s is refused. Set base_url to the final URL", req.URL.Host)
	}
	return nil
}
