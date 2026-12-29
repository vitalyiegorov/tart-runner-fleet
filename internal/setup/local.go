package setup

import (
	"bufio"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/vitalyiegorov/tart-runner-fleet/internal/adapters/githubscaleset"
	"github.com/vitalyiegorov/tart-runner-fleet/internal/adapters/podman"
	"github.com/vitalyiegorov/tart-runner-fleet/internal/adapters/tart"
	"github.com/vitalyiegorov/tart-runner-fleet/internal/autoupdate"
	"github.com/vitalyiegorov/tart-runner-fleet/internal/domain"
	"github.com/vitalyiegorov/tart-runner-fleet/internal/executor"
	"github.com/vitalyiegorov/tart-runner-fleet/internal/hostpaths"
	"github.com/vitalyiegorov/tart-runner-fleet/internal/imagebuild"
	"github.com/vitalyiegorov/tart-runner-fleet/internal/provision"
)

var (
	// serviceTart is where the LaunchAgent's own PATH finds Tart.
	serviceTart = []string{"/opt/homebrew/bin/tart", "/usr/local/bin/tart"}
	// servicePodman is where the systemd unit's own PATH finds Podman.
	servicePodman = []string{"/usr/local/bin/podman", "/usr/bin/podman", "/bin/podman"}
)

// ForThisHost is a setup of this machine and this account, from the release this
// executable belongs to.
func ForThisHost(ctx context.Context, in io.Reader, out io.Writer, command autoupdate.Command, version string) (Setup, error) {
	// Before anything is written: root's files would shut this account out for good.
	if os.Geteuid() == 0 {
		return Setup{}, errors.New("run this without sudo, as the user whose account will run the jobs")
	}
	if runtime.GOOS == "linux" {
		return forLinux(ctx, in, out, command, version)
	}
	return forMac(in, out, command, version)
}

// forEither is what a setup has on both systems.
func forEither(in io.Reader, out io.Writer, command autoupdate.Command, version string) Setup {
	return Setup{
		Layout: hostpaths.Default(), Version: version, In: bufio.NewReader(in), Out: out, Remote: remote(os.Getenv("SSH_CONNECTION")),
		Web: "https://github.com", API: "https://api.github.com", HTTP: &http.Client{Timeout: 30 * time.Second},
		Command: command,
		Provision: func(cfg githubscaleset.GitHubAppAdminConfig) (provision.Client, error) {
			return githubscaleset.NewProvisioner(cfg)
		},
		Retirer: func(cfg githubscaleset.GitHubAppAdminConfig) (provision.Retirer, error) {
			return githubscaleset.NewRetirer(cfg)
		},
		// The port is fixed in the authority service of both systems.
		HealthAddress: "127.0.0.1:9876", Poll: 2 * time.Second, ReadyAttempts: 150,
	}
}

func forMac(in io.Reader, out io.Writer, command autoupdate.Command, version string) (Setup, error) {
	builder, err := imagebuild.ForThisHost(out)
	if err != nil {
		return Setup{}, err
	}
	if home := os.Getenv("TART_HOME"); home != "" {
		return Setup{}, fmt.Errorf("the service cannot see TART_HOME=%q; unset it and keep the VMs in ~/.tart", home)
	}
	s := forEither(in, out, command, version)
	s.platform, s.ReleaseDir = mac, builder.ReleaseDir
	s.Machine = func(ctx context.Context) (Machine, error) {
		return measureMac(ctx, command, filepath.Dir(s.Layout.Root))
	}
	s.Missing = func(ctx context.Context, buildsImage bool) []string {
		missing := macAccount(ctx, command, s.Layout.ServiceDomain)
		if buildsImage {
			return append(missing, builder.Host.Missing(ctx)...)
		}
		return append(missing, builder.Host.Unsupported(ctx)...)
	}
	s.Guests = (&tart.Adapter{}).List
	s.BuildImage = func(ctx context.Context, name string) error {
		return builder.Build(ctx, imagebuild.Request{Name: name, RunnerVersion: imagebuild.DefaultRunnerVersion,
			RunnerSHA256: imagebuild.DefaultRunnerSHA256})
	}
	s.CleanBuild = builder.Clean
	return s, nil
}

func forLinux(ctx context.Context, in io.Reader, out io.Writer, command autoupdate.Command, version string) (Setup, error) {
	builder, err := imagebuild.LinuxForThisHost(out)
	if err != nil {
		return Setup{}, err
	}
	account, err := user.Current()
	if err != nil {
		return Setup{}, err
	}
	// Without a session there is no answer, which setup and uninstall report themselves.
	environment, _ := command.Run(ctx, "systemctl", "--user", "show-environment")
	if err := agree(string(environment)); err != nil {
		return Setup{}, err
	}
	s := forEither(in, out, command, version)
	s.platform, s.ReleaseDir = linux, builder.ReleaseDir
	if os.Getenv("DISPLAY") != "" || os.Getenv("WAYLAND_DISPLAY") != "" {
		// The browser must neither keep setup waiting nor end with it.
		s.platform.browser = []string{"systemd-run", "--user", "--quiet", "--collect", "--property=KillMode=process",
			"--setenv=DISPLAY", "--setenv=WAYLAND_DISPLAY", "xdg-open"}
	}
	s.Machine = func(context.Context) (Machine, error) {
		return measureLinux("/proc/meminfo", filepath.Dir(s.Layout.Root))
	}
	s.Missing = func(ctx context.Context, _ bool) []string {
		return linuxAccount(ctx, command, runtime.GOOS+"/"+runtime.GOARCH, account.Username)
	}
	s.Guests = func(ctx context.Context) ([]executor.Instance, error) { return containers(ctx, command) }
	s.BuildImage = func(ctx context.Context, name string) error {
		return builder.Build(ctx, imagebuild.Request{Name: name, RunnerVersion: imagebuild.DefaultRunnerVersion,
			RunnerSHA256: imagebuild.DefaultLinuxRunnerSHA256})
	}
	return s, nil
}

// remote is this machine as the operator's own computer reached it: SSH_CONNECTION holds
// both ends of the connection, this one last.
func remote(connection string) string {
	ends := strings.Fields(connection)
	account, err := user.Current()
	if len(ends) != 4 || err != nil {
		return ""
	}
	address := account.Username + "@" + ends[2]
	if ends[3] != "22" {
		return "-p " + ends[3] + " " + address
	}
	return address
}

// measureMac reads the size of this Mac, and of the disk that holds directory.
func measureMac(ctx context.Context, command autoupdate.Command, directory string) (Machine, error) {
	output, err := command.Run(ctx, "sysctl", "-n", "hw.ncpu", "hw.memsize")
	if err != nil {
		return Machine{}, err
	}
	var cpu int
	var memory int64
	if _, err := fmt.Sscan(string(output), &cpu, &memory); err != nil {
		return Machine{}, fmt.Errorf("read sysctl: %w", err)
	}
	return withDisk(Machine{CPU: cpu, MemoryGB: int(memory >> 30)}, directory)
}

// measureLinux reads the size of this machine from meminfo, and the system disk, which the
// daemon guards. The images are on the disk of this account's directory.
func measureLinux(meminfo, directory string) (Machine, error) {
	body, err := os.ReadFile(meminfo) // #nosec G304 -- the kernel's own file.
	if err != nil {
		return Machine{}, err
	}
	var kilobytes int64
	if _, err := fmt.Sscanf(string(body), "MemTotal: %d kB", &kilobytes); err != nil {
		return Machine{}, fmt.Errorf("read %s: %w", meminfo, err)
	}
	machine, err := withDisk(Machine{CPU: runtime.NumCPU(), MemoryGB: int(kilobytes >> 20)}, "/")
	store, storeErr := withDisk(Machine{}, directory)
	machine.StoreGB = store.FreeGB
	return machine, errors.Join(err, storeErr)
}

func withDisk(m Machine, directory string) (Machine, error) {
	var volume syscall.Statfs_t
	if err := syscall.Statfs(directory, &volume); err != nil {
		return Machine{}, err
	}
	// In binary units, like the daemon's own floor.
	gigabytes := func(blocks uint64) int { return int(blocks * uint64(volume.Bsize) >> 30) } // #nosec G115 -- a disk is smaller than an exabyte.
	m.DiskGB, m.FreeGB = gigabytes(volume.Blocks), gigabytes(volume.Bavail)
	m.StoreGB = m.FreeGB
	return m, nil
}

// macAccount lists what keeps a service of this account from running guests.
func macAccount(ctx context.Context, command autoupdate.Command, domain string) []string {
	var missing []string
	if path, err := exec.LookPath("tart"); err == nil && !slices.Contains(serviceTart, path) {
		missing = append(missing, "the service looks for Tart in "+strings.Join(serviceTart, " and ")+", and this one is "+path)
	}
	if _, err := command.Run(ctx, "launchctl", "print", domain); err != nil {
		missing = append(missing, "this account has no desktop session; log in on the Mac itself or by Screen Sharing, not only over ssh")
	}
	return missing
}

// podmanInfo is what decides whether Podman can run a job here.
type podmanInfo struct {
	Version struct{ Version string }
	Host    struct {
		CgroupVersion     string
		CgroupControllers []string
		IDMappings        struct{ UIDMap, GIDMap []struct{ Size int } }
		Security          struct{ Rootless bool }
	}
}

// linuxAccount lists what keeps a service of this account from running containers.
func linuxAccount(ctx context.Context, command autoupdate.Command, system, name string) []string {
	if system != "linux/amd64" {
		return []string{"an x86-64 machine is required; this one is " + system}
	}
	var missing []string
	if output, err := command.Run(ctx, "systemctl", "--user", "show-environment"); err != nil {
		missing = append(missing, fmt.Sprintf("this account has no systemd session (%s); log in as %s itself, not with su or sudo", lastLine(output, err), name))
	}
	if output, err := command.Run(ctx, "loginctl", "show-user", name, "--property=Linger"); err != nil || lastLine(output, nil) != "Linger=yes" {
		missing = append(missing, "the services of this account end when it logs out; run: sudo loginctl enable-linger "+name)
	}
	path, err := exec.LookPath("podman")
	if err != nil {
		return append(missing, "Podman is not installed; run: sudo apt install podman (Ubuntu, Debian), sudo dnf install podman (Fedora) or sudo pacman -S podman (Arch)")
	}
	if !slices.Contains(servicePodman, path) {
		missing = append(missing, "the service looks for Podman in "+strings.Join(servicePodman, ", ")+", and this one is "+path)
	}
	output, err := command.Run(ctx, "podman", "info", "--format", "{{json .}}")
	var info podmanInfo
	var major, minor int
	if err == nil && json.Unmarshal([]byte(lastLine(output, nil)), &info) == nil {
		_, _ = fmt.Sscanf(info.Version.Version, "%d.%d", &major, &minor)
	}
	if major == 0 {
		return append(missing, "Podman does not work for this account: "+lastLine(output, err))
	}
	if major < 4 || major == 4 && minor < 9 {
		missing = append(missing, "Podman 4.9 or later is required; this one is "+info.Version.Version)
	}
	if !info.Host.Security.Rootless {
		return append(missing, "Podman must run without root; it answers for another account")
	}
	tooFew := func(ranges []struct{ Size int }) bool {
		ids := 0
		for _, one := range ranges {
			ids += one.Size
		}
		// Ubuntu's own accounts end at 65534.
		return ids < 65535
	}
	if tooFew(info.Host.IDMappings.UIDMap) || tooFew(info.Host.IDMappings.GIDMap) {
		missing = append(missing, "this account has fewer than 65535 user and group IDs for containers; if no line of /etc/subuid and /etc/subgid has these, run: "+
			"sudo usermod --add-subuids 100000-165535 --add-subgids 100000-165535 "+name+" && podman system migrate")
	}
	controllers := info.Host.CgroupControllers
	if info.Host.CgroupVersion != "v2" || !slices.Contains(controllers, "cpu") || !slices.Contains(controllers, "memory") {
		missing = append(missing, "this account may not limit the CPU and memory of its containers (cgroup "+info.Host.CgroupVersion+", "+strings.Join(controllers, " ")+
			"); see \"CPU and memory limits\" in INSTALL-linux.md")
	}
	return missing
}

// agree refuses a session that does not see what the services of this account see, whose
// environment is given: the units and the image would be in one place and looked for in
// another.
func agree(environment string) error {
	service := func(name string) string {
		_, value, _ := strings.Cut("\n"+environment, "\n"+name+"=")
		value, _, _ = strings.Cut(value, "\n")
		return value
	}
	var wrong []error
	for _, name := range []string{"CONTAINER_HOST", "CONTAINER_CONNECTION"} {
		if os.Getenv(name) != "" || service(name) != "" {
			wrong = append(wrong, fmt.Errorf("%s sends Podman to another machine; unset it here and for the services of this account (systemctl --user unset-environment %s)", name, name))
		}
	}
	home := os.Getenv("HOME")
	here := hostpaths.For("linux", home, "", os.Getenv, 0)
	there := hostpaths.For("linux", cmp.Or(service("HOME"), home), "", service, 0)
	if here != there {
		wrong = append(wrong, fmt.Errorf("this session uses %s and %s, and the services of this account %s and %s; give both the same XDG_DATA_HOME, XDG_CONFIG_HOME and HOME",
			here.Root, here.UnitsDir, there.Root, there.UnitsDir))
	}
	return errors.Join(wrong...)
}

// lastLine is what a command said last, or why it could not run.
func lastLine(output []byte, err error) string {
	text := strings.TrimSpace(string(output))
	if text == "" && err != nil {
		return err.Error()
	}
	return text[strings.LastIndex(text, "\n")+1:]
}

// containers lists the containers of this account, and the images setup built.
func containers(ctx context.Context, command autoupdate.Command) ([]executor.Instance, error) {
	found, err := (&podman.Adapter{Runner: podmanRunner{command}}).List(ctx)
	if err != nil {
		return nil, err
	}
	output, err := command.Run(ctx, "podman", "images", "--filter", "reference="+imagebuild.LinuxReference(linuxImage)+"-*:latest", "--format", "{{.Repository}}")
	if err != nil {
		return nil, fmt.Errorf("podman images: %w", err)
	}
	for _, image := range strings.Fields(string(output)) {
		found = append(found, executor.Instance{Name: strings.TrimPrefix(image, imagebuild.LinuxReference("")), Power: domain.InstancePowerStopped})
	}
	return found, nil
}

// podmanRunner is the adapter's runner on top of setup's one command port.
type podmanRunner struct{ command autoupdate.Command }

func (r podmanRunner) Run(ctx context.Context, args ...string) ([]byte, error) {
	return r.command.Run(ctx, "podman", args...)
}
