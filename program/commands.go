package program

// The commands: notmuchui's own part of the program.

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/alecthomas/kong"
	"github.com/rs/zerolog"
	"gopkg.in/yaml.v3"

	"github.com/deweysasser/notmuchui/internal/archive"
	"github.com/deweysasser/notmuchui/internal/rpc"
	"github.com/deweysasser/notmuchui/internal/web"
)

// Mail is how to reach an archive.
type Mail struct {
	Program       string   `help:"The notmuch program: notmuch or notmuchmore." default:"notmuch"`
	NotmuchConfig string   `help:"notmuch's configuration file. Default: notmuch's own rules." type:"path"`
	NewTag        string   `help:"The tag that marks new mail until the index job is done." default:"new"`
	Danger        []string `help:"A tag that needs confirmation, as TAG=REASON. Can be repeated." sep:"none" default:"purge=Archives can be set up to delete mail with this tag."`
	Reserved      []string `help:"A tag that cannot be changed here; a final * matches any ending. Can be repeated." sep:"none" default:"purge-since-*"`
}

func (m Mail) open(ctx context.Context, state string, log zerolog.Logger) (*archive.Archive, error) {
	danger := map[string]string{}
	for _, d := range m.Danger {
		tag, why, ok := strings.Cut(d, "=")
		if !ok || tag == "" || why == "" {
			return nil, fmt.Errorf("--danger must be like TAG=REASON, not %q", d)
		}
		danger[tag] = why
	}
	return archive.Open(ctx, archive.Config{Program: m.Program, NotmuchConfig: m.NotmuchConfig, StateDir: state,
		NewTag: m.NewTag, Danger: danger, Reserved: m.Reserved}, log)
}

// Local runs both parts for one user.
type Local struct {
	Mail
	Port  int    `help:"Port on 127.0.0.1." default:"8420"`
	State string `help:"Where to keep rules and changes. Default: $XDG_STATE_HOME/notmuchui or ~/.local/state/notmuchui." type:"path"`
}

func (l Local) Run(ctx context.Context, kctx *kong.Context) error {
	log := *zerolog.Ctx(ctx)
	if l.State == "" {
		base := os.Getenv("XDG_STATE_HOME")
		if base == "" {
			home, err := os.UserHomeDir()
			if err != nil {
				return err
			}
			base = filepath.Join(home, ".local", "state")
		}
		l.State = filepath.Join(base, "notmuchui")
	}
	a, err := l.open(ctx, l.State, log)
	if err != nil {
		return err
	}
	closed := false
	defer func() {
		if !closed {
			_ = a.Close()
		}
	}()
	listener, err := l.listen()
	if err != nil {
		return err
	}
	address := "http://" + listener.Addr().String()
	token := rand.Text()
	site, err := web.New(web.Config{PublicURL: address, LocalToken: token,
		// The name is part of the address, and unknown to other servers here.
		Archives: []web.Archive{{Name: "mail-" + strings.ToLower(rand.Text()), Title: "Mail", Service: a}}}, log)
	if err != nil {
		return err
	}
	_, _ = fmt.Fprintf(kctx.Stdout, "Open %s/login?token=%s\nThis address gives access to your mail. Stop with Ctrl-C.\n", address, token)
	said := make(chan struct{})
	context.AfterFunc(ctx, func() {
		_, _ = fmt.Fprintln(kctx.Stderr, "\nStopping. This can take some seconds. A change that is under way can be undone later.")
		close(said)
	})
	err = serve(ctx, listener, site)
	closed = true
	err = errors.Join(err, a.Close())
	if ctx.Err() != nil {
		<-said
		_, _ = fmt.Fprintln(kctx.Stderr, "Stopped.")
		if os.Getenv("SSH_CONNECTION") != "" {
			_, _ = fmt.Fprintln(kctx.Stderr, "If ssh does not end, the browser still uses its tunnel: close the page or press Ctrl-C again.")
		}
	}
	return err
}

func (l Local) listen() (net.Listener, error) {
	return net.Listen("tcp", net.JoinHostPort("127.0.0.1", strconv.Itoa(l.Port)))
}

// Archive runs a helper.
type Archive struct {
	Mail
	Socket string `help:"Unix socket to listen on. Not needed when systemd passes one." type:"path"`
	State  string `help:"Where to keep rules and changes." env:"STATE_DIRECTORY" required:"" type:"path"`
}

func (a Archive) Run(ctx context.Context) error {
	log := *zerolog.Ctx(ctx)
	listener, err := a.listen()
	if err != nil {
		return err
	}
	defer listener.Close()
	helper, err := a.open(ctx, a.State, log)
	if err != nil {
		return err
	}
	defer helper.Close()
	log.Info().Msg("ready")
	return serve(ctx, listener, rpc.Handler(helper, log))
}

func (a Archive) listen() (net.Listener, error) {
	if os.Getenv("LISTEN_PID") == strconv.Itoa(os.Getpid()) && os.Getenv("LISTEN_FDS") == "1" {
		f := os.NewFile(3, "systemd socket")
		defer f.Close()
		l, err := net.FileListener(f)
		if err != nil {
			return nil, err
		}
		if l.Addr().Network() != "unix" {
			return nil, errors.New("systemd must pass a Unix socket")
		}
		return l, nil
	}
	if a.Socket == "" {
		return nil, errors.New("name a --socket, or start this from a systemd socket")
	}
	if info, err := os.Lstat(a.Socket); err == nil && info.Mode()&os.ModeSocket != 0 {
		if c, err := net.Dial("unix", a.Socket); err == nil {
			_ = c.Close()
			return nil, fmt.Errorf("%s is in use", a.Socket)
		}
		if err := os.Remove(a.Socket); err != nil {
			return nil, err
		}
	}
	// Only this user may connect; systemd sockets can let others in.
	old := syscall.Umask(0o177)
	defer syscall.Umask(old)
	return net.Listen("unix", a.Socket)
}

// Web runs the site.
type Web struct {
	Config string `help:"Configuration file." type:"existingfile" required:""`
}

type webConfig struct {
	Listen    string `yaml:"listen"`
	PublicURL string `yaml:"public_url"`
	OIDC      struct {
		Issuer           string   `yaml:"issuer"`
		ClientID         string   `yaml:"client_id"`
		ClientSecretFile string   `yaml:"client_secret_file"`
		Scopes           []string `yaml:"scopes"`
		GroupsClaim      string   `yaml:"groups_claim"`
	} `yaml:"oidc"`
	Archives []struct {
		Name     string   `yaml:"name"`
		Title    string   `yaml:"title"`
		Socket   string   `yaml:"socket"`
		Groups   []string `yaml:"groups"`
		Subjects []string `yaml:"subjects"`
	} `yaml:"archives"`
}

func (c Web) read() (string, web.Config, error) {
	var out web.Config
	f, err := os.Open(c.Config)
	if err != nil {
		return "", out, err
	}
	defer f.Close()
	in := webConfig{Listen: "127.0.0.1:8420"}
	in.OIDC.GroupsClaim = "groups"
	in.OIDC.Scopes = []string{"profile", "email", "groups"}
	d := yaml.NewDecoder(f)
	d.KnownFields(true)
	if err := d.Decode(&in); err != nil {
		return "", out, fmt.Errorf("%s: %w", c.Config, err)
	}
	if in.OIDC.Issuer == "" || in.OIDC.ClientID == "" || in.OIDC.ClientSecretFile == "" || len(in.Archives) == 0 {
		return "", out, fmt.Errorf("%s: oidc needs issuer, client_id and client_secret_file, and there must be an archive", c.Config)
	}
	secret, err := os.ReadFile(os.ExpandEnv(in.OIDC.ClientSecretFile))
	if err != nil {
		return "", out, err
	}
	public := strings.TrimSuffix(in.PublicURL, "/")
	out = web.Config{PublicURL: public, OIDC: &web.OIDC{Issuer: in.OIDC.Issuer, ClientID: in.OIDC.ClientID,
		ClientSecret: strings.TrimSpace(string(secret)), RedirectURL: public + "/oidc/callback",
		GroupsClaim: in.OIDC.GroupsClaim, Scopes: in.OIDC.Scopes}}
	seen := map[string]bool{}
	for _, a := range in.Archives {
		if a.Name == "" || strings.ContainsAny(a.Name, "/?#%. ") || seen[a.Name] || a.Socket == "" {
			return "", out, fmt.Errorf("%s: each archive needs a simple name of its own and a socket", c.Config)
		}
		if len(a.Groups)+len(a.Subjects) == 0 {
			return "", out, fmt.Errorf("%s: nobody may use the archive %s; give it groups or subjects", c.Config, a.Name)
		}
		seen[a.Name] = true
		if a.Title == "" {
			a.Title = a.Name
		}
		out.Archives = append(out.Archives, web.Archive{Name: a.Name, Title: a.Title, Service: rpc.NewClient(a.Socket),
			Groups: a.Groups, Subjects: a.Subjects})
	}
	return in.Listen, out, nil
}

func (c Web) Run(ctx context.Context) error {
	log := *zerolog.Ctx(ctx)
	address, cfg, err := c.read()
	if err != nil {
		return err
	}
	site, err := web.New(cfg, log)
	if err != nil {
		return err
	}
	listener, err := net.Listen("tcp", address)
	if err != nil {
		return err
	}
	log.Info().Str("address", listener.Addr().String()).Msg("ready")
	return serve(ctx, listener, site)
}

// serve answers until ctx ends, and then finishes what is under way.
func serve(ctx context.Context, l net.Listener, h http.Handler) error {
	s := http.Server{Handler: h, ReadHeaderTimeout: 10 * time.Second, ReadTimeout: 30 * time.Second, IdleTimeout: 2 * time.Minute}
	done := make(chan error, 1)
	go func() {
		<-ctx.Done()
		end, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		done <- s.Shutdown(end)
	}()
	if err := s.Serve(l); !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return <-done
}
