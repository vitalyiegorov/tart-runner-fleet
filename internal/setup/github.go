package setup

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"html/template"
	"io"
	"net"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/vitalyiegorov/tart-runner-fleet/internal/adapters/githubscaleset"
)

// browserTimeout is how long GitHub keeps an unfinished App registration.
const browserTimeout = time.Hour

// permissions is everything the App asks for. docs/SECURITY.md says why, and a
// test compares the two.
func permissions(organization bool) map[string]string {
	if organization {
		return map[string]string{"actions": "read", "metadata": "read", "organization_self_hosted_runners": "write"}
	}
	return map[string]string{"actions": "read", "metadata": "read", "administration": "write"}
}

type repository struct {
	FullName string `json:"full_name"`
	Private  bool   `json:"private"`
	Archived bool   `json:"archived"`
}

// registration is the part of a new App that setup keeps. GitHub also returns
// two secrets this node has no use for, and they are never read.
type registration struct {
	ClientID string `json:"client_id"`
	Slug     string `json:"slug"`
	URL      string `json:"html_url"`
	Key      string `json:"pem"`
	Owner    struct {
		Login string `json:"login"`
	} `json:"owner"`
}

var page = template.Must(template.New("").Parse(`<!DOCTYPE html><meta charset="utf-8"><title>Unyoke setup</title>
<form method="post" action="{{.Action}}"><input type="hidden" name="manifest" value="{{.Manifest}}">
<p>GitHub will ask you to create the App this machine signs in with. <button>Continue to GitHub</button></p></form>
<script>document.forms[0].submit()</script>
`))

// register creates the GitHub App. The browser posts a manifest from a page on
// this machine, GitHub sends it back here with a code, and the code buys the
// App's key. The key goes from GitHub to this process and nowhere else.
func (s Setup) register(ctx context.Context, r record) (registration, error) {
	ctx, cancel := context.WithTimeout(ctx, browserTimeout)
	defer cancel()
	listener, err := (&net.ListenConfig{}).Listen(ctx, "tcp", "127.0.0.1:0")
	if err != nil {
		return registration{}, err
	}
	home := "http://" + listener.Addr().String()
	manifest, _ := json.Marshal(map[string]any{
		"name": r.Node, "url": "https://github.com/" + repositoryName, "redirect_url": home + "/created", "public": false,
		"description":         "Lets one machine run GitHub Actions jobs for " + r.Scope,
		"default_permissions": permissions(r.organization()),
	}) // strings and a boolean always encode
	owner, _, _ := strings.Cut(r.Scope, "/")
	state := random(16)
	type result struct {
		app registration
		err error
	}
	results := make(chan result, 1)
	var answered atomic.Bool
	mux := http.NewServeMux()
	mux.HandleFunc("GET /{$}", func(w http.ResponseWriter, _ *http.Request) {
		_ = page.Execute(w, map[string]string{"Action": s.apps(r) + "/new?state=" + state, "Manifest": string(manifest)})
	})
	mux.HandleFunc("GET /created", func(w http.ResponseWriter, req *http.Request) {
		// The code works once, so a reloaded page must not try it again.
		if req.FormValue("state") != state || req.FormValue("code") == "" || answered.Swap(true) {
			http.Error(w, "This is not the answer to this setup. Start again from the address in the terminal.", http.StatusBadRequest)
			return
		}
		var app registration
		_, err := s.call(ctx, http.MethodPost, "/app-manifests/"+url.PathEscape(req.FormValue("code"))+"/conversions", "", &app)
		if err == nil && (app.ClientID == "" || app.Slug == "" || app.Key == "") {
			err = errors.New("GitHub described the new App incompletely")
		}
		if err != nil {
			err = fmt.Errorf("%w; if %s lists an App named %s, delete it there and run setup again", err, s.apps(r), r.Node)
		}
		// GitHub installs a private App only on the account that owns it. Another
		// account is a wrong login, or somebody who sent their own App here.
		if err == nil && !strings.EqualFold(app.Owner.Login, owner) {
			err = fmt.Errorf("the App belongs to %q, not to %s; delete it at %s, sign in to GitHub as %s and run setup again",
				app.Owner.Login, owner, app.URL, owner)
		}
		if err != nil {
			http.Error(w, "GitHub did not finish the App. The terminal says why.", http.StatusBadGateway)
		} else {
			http.Redirect(w, req, s.Web+"/apps/"+url.PathEscape(app.Slug)+"/installations/new", http.StatusFound)
		}
		results <- result{app, err}
	})
	server := &http.Server{ReadHeaderTimeout: 10 * time.Second, Handler: http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		// Another site can point its own name at this address, but not change this header.
		if req.Host != listener.Addr().String() {
			http.Error(w, "unknown host", http.StatusForbidden)
			return
		}
		mux.ServeHTTP(w, req)
	})}
	go func() { _ = server.Serve(listener) }()
	defer func() {
		closing, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()
		_ = server.Shutdown(closing)
	}()
	s.browse(ctx, "Create the App in the browser window that opens", home+"/")
	if s.Remote != "" {
		_, port, _ := net.SplitHostPort(listener.Addr().String())
		s.say("If your browser is on another computer, run this there first, and open the address on it:\n  ssh -N -L %[1]s:127.0.0.1:%[1]s %[2]s\n", port, s.Remote)
	}
	select {
	case <-ctx.Done():
		return registration{}, fmt.Errorf("the App was not created: %w", ctx.Err())
	case result := <-results:
		return result.app, result.err
	}
}

// apps is where the account that owns the App keeps its Apps.
func (s Setup) apps(r record) string {
	owner, _, _ := strings.Cut(r.Scope, "/")
	if r.OwnedByOrganization {
		return s.Web + "/organizations/" + owner + "/settings/apps"
	}
	return s.Web + "/settings/apps"
}

// browse opens a page, and names it for the operator whose browser did not.
func (s Setup) browse(ctx context.Context, what, address string) {
	s.say("\n%s:\n  %s\n", what, address)
	if open := s.platform.browser; len(open) > 0 {
		_, _ = s.Command.Run(ctx, open[0], append(open[1:len(open):len(open)], address)...)
	}
}

// call makes one API request. A status that is not a success is an error, and no
// error carries the address or the answer, because either can hold a secret.
func (s Setup) call(ctx context.Context, method, path, bearer string, answer any) (int, error) {
	req, err := http.NewRequestWithContext(ctx, method, s.API+path, nil) // #nosec G704 -- GitHub's own address and a validated name.
	if err != nil {
		return 0, errors.New("the GitHub request could not be made")
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	if bearer != "" {
		req.Header.Set("Authorization", "Bearer "+bearer)
	}
	resp, err := s.HTTP.Do(req) // #nosec G704 -- as above.
	if err != nil {
		var failed *url.Error
		if errors.As(err, &failed) {
			err = failed.Err
		}
		return 0, fmt.Errorf("GitHub cannot be reached: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode/100 != 2 {
		return resp.StatusCode, fmt.Errorf("GitHub answered %d", resp.StatusCode)
	}
	if answer != nil {
		if err := json.NewDecoder(io.LimitReader(resp.Body, 8<<20)).Decode(answer); err != nil {
			return resp.StatusCode, errors.New("GitHub's answer could not be read")
		}
	}
	return resp.StatusCode, nil
}

// organization says whether an account is an organization, which decides who may own
// the App and what it must ask for.
func (s Setup) organization(ctx context.Context, owner string) (bool, error) {
	var account struct {
		Type string `json:"type"`
	}
	status, err := s.call(ctx, http.MethodGet, "/users/"+owner, "", &account)
	if status == http.StatusNotFound {
		return false, fmt.Errorf("GitHub has no account named %s", owner)
	}
	return account.Type == "Organization", err
}

// installation is where an App may act. Selection is "all" or "selected" repositories.
type installation struct {
	ID        int64  `json:"id"`
	Selection string `json:"repository_selection"`
}

// installation finds where the App is installed. A private App can be installed only on
// the account that owns it, so there is one at most, whatever repositories it covers.
// An ID of zero means that there is none, or that the App itself is gone.
func (s Setup) installation(ctx context.Context, r record, key *githubscaleset.PrivateKeySecret) (installation, error) {
	token, err := key.AppJWT(r.ClientID, time.Now())
	if err != nil {
		return installation{}, err
	}
	var found []installation
	status, err := s.call(ctx, http.MethodGet, "/app/installations", token, &found)
	switch {
	case status == http.StatusNotFound || status == http.StatusUnauthorized:
		return installation{}, nil
	case err != nil:
		return installation{}, err
	case found == nil || len(found) > 0 && found[0].ID <= 0:
		return installation{}, errors.New("GitHub's answer names no installation")
	case len(found) == 0:
		return installation{}, nil
	}
	return found[0], nil
}

// awaitInstallation waits until the operator has installed the App.
func (s Setup) awaitInstallation(ctx context.Context, r record, key *githubscaleset.PrivateKeySecret) (installation, error) {
	ctx, cancel := context.WithTimeout(ctx, browserTimeout)
	defer cancel()
	for asked := false; ; asked = true {
		found, err := s.installation(ctx, r, key)
		if found.ID > 0 || err != nil && ctx.Err() == nil {
			return found, err
		}
		if !asked {
			s.say("\nWaiting for the App to be installed on %[1]s. If no page asks for it, open:\n  %[2]s/apps/%[3]s/installations/new\nIf %[1]s is the wrong name, press Ctrl-C and start over with:\n  %[4]s\n", r.Scope, s.Web, r.Slug, s.uninstall())
		}
		select {
		case <-ctx.Done():
			return installation{}, fmt.Errorf("the App was not installed on %s: %w", r.Scope, ctx.Err())
		case <-time.After(s.Poll):
		}
	}
}

// repositories lists what the operator let the App see, within the scope.
func (s Setup) repositories(ctx context.Context, r record, place installation, key *githubscaleset.PrivateKeySecret) ([]repository, error) {
	tokens, err := githubscaleset.NewInstallationTokenSource(githubscaleset.InstallationTokenConfig{APIBaseURL: s.API,
		ClientID: r.ClientID, InstallationID: place.ID, PrivateKey: key, HTTP: s.HTTP})
	if err != nil {
		return nil, err
	}
	token, err := tokens.Token(ctx)
	if err != nil {
		return nil, err
	}
	var all []repository
	for number, total := 1, 1; (number-1)*100 < total; number++ {
		var answer struct {
			Total        int          `json:"total_count"`
			Repositories []repository `json:"repositories"`
		}
		if _, err := s.call(ctx, http.MethodGet, "/installation/repositories?per_page=100&page="+strconv.Itoa(number), token, &answer); err != nil {
			return nil, err
		}
		total = answer.Total
		all = append(all, answer.Repositories...)
	}
	settings := fmt.Sprintf("change them at %s/apps/%s/installations/new and run setup again", s.Web, r.Slug)
	// For one repository the App may administer what it sees, and "all" includes every
	// repository that is created later.
	if !r.organization() && (place.Selection != "selected" || slices.ContainsFunc(all, func(found repository) bool { return !strings.EqualFold(found.FullName, r.Scope) })) {
		return nil, fmt.Errorf("the App can change more repositories than %s; choose \"Only select repositories\" and only that one: %s\nIf the name is wrong, start over with:\n  %s",
			r.Scope, settings, s.uninstall())
	}
	all = slices.DeleteFunc(all, func(found repository) bool { return found.Archived })
	if len(all) == 0 {
		return nil, errors.New("the App can see no repository that is not archived; " + settings)
	}
	// Every poll asks GitHub about each repository in turn.
	if len(all) > maxRepositories {
		return nil, fmt.Errorf("the App can see %d repositories and one machine serves up to %d; choose \"Only select repositories\": %s",
			len(all), maxRepositories, settings)
	}
	return all, nil
}

func random(bytes int) string {
	value := make([]byte, bytes)
	_, _ = rand.Read(value) // it never fails: https://pkg.go.dev/crypto/rand#Read
	return hex.EncodeToString(value)
}
