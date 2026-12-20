//go:build linux

package hostagent

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"

	"golang.org/x/sys/unix"

	"github.com/moeryomenko/k8labs/internal/agent"
)

// ObserveInstall checks the publication against this prepared operation and
// its held fence. A retry in a fresh process must supply the original approved
// credentials to PrepareInstall. A partial installation requires recovery.
func (p *PreparedInstall) ObserveInstall(ctx context.Context) (bool, error) {
	if p == nil || p.backend == nil {
		return false, errors.New("prepared install required")
	}

	if err := validateInstallContext(ctx); err != nil {
		return false, err
	}

	if err := p.fence.Check(ctx); err != nil {
		return false, err
	}

	root := p.backend.inputs.Quadlet.Root

	count, err := p.countPublishedPaths(
		p.report.UnitPath, p.report.SettingsPath, p.report.Staged.State,
		filepath.Join(root, "tls"), filepath.Join(root, "ssh"),
	)
	if err != nil || count == 0 {
		return false, err
	}

	if count != 5 {
		return false, errors.New("HostAgent installation is partially published")
	}

	if err := p.verifyInstall(ctx, root); err != nil {
		return false, err
	}

	return true, nil
}

func (p *PreparedInstall) countPublishedPaths(paths ...string) (int, error) {
	if err := checkPrivateParent(p.backend.inputs.Quadlet.Root); err != nil {
		return 0, err
	}

	if err := checkPrivateParent(p.backend.inputs.Quadlet.UnitDir); err != nil {
		return 0, err
	}

	count := 0

	for _, path := range paths {
		_, err := os.Lstat(path)
		switch {
		case err == nil:
			count++
		case !errors.Is(err, os.ErrNotExist):
			return 0, err
		}
	}

	return count, nil
}

func (p *PreparedInstall) verifyInstall(ctx context.Context, root string) error {
	if err := p.backend.Check(ctx, p.plan); err != nil {
		return err
	}

	if err := CheckSocketRoot(p.report.SocketRoot); err != nil {
		return err
	}

	settings := p.backend.settingsDocument(p.plan, p.report.UnitPath)
	for _, document := range []struct{ path, raw string }{
		{p.report.UnitPath, p.plan.Unit}, {p.report.SettingsPath, settings.Render()},
	} {
		if err := verifyPublishedDocument(document.path, document.raw); err != nil {
			return err
		}
	}

	if err := p.verifyCredentials(root); err != nil {
		return err
	}

	report, err := p.completedReport(ctx)
	if err != nil {
		return err
	}

	expected := expectedStagedManifest(report.Staged.State, p.backend.inputs.Artifacts)
	if report.Manifest.Firmware != expected.Firmware || !maps.Equal(report.Manifest.Images, expected.Images) {
		return errors.New("published artifact manifest differs from the approved inputs")
	}

	return p.fence.Check(ctx)
}

func (p *PreparedInstall) verifyCredentials(root string) error {
	fd, err := unix.Open(root, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_CLOEXEC|unix.O_NOFOLLOW, 0)
	if err != nil {
		return err
	}
	defer func() { _ = unix.Close(fd) }()

	if _, err := checkPublished(fd, "tls", p.backend.inputs.TLS); err != nil {
		return err
	}

	_, err = checkPrivateDirectory(fd, "ssh", []credentialFile{
		{prepareSSHPrivateFile, p.backend.inputs.SSHPrivate}, {prepareSSHPublicFile, p.backend.inputs.SSHPublic},
	})

	return err
}

func verifyPublishedDocument(path, want string) error {
	fd, err := unix.Open(path, unix.O_RDONLY|unix.O_CLOEXEC|unix.O_NOFOLLOW|unix.O_NONBLOCK, 0)
	if err != nil {
		return err
	}

	file := os.NewFile(uintptr(fd), path)

	info, err := file.Stat()
	if err != nil {
		_ = file.Close()
		return err
	}

	if err := validatePrivateFile(credentialFile{filepath.Base(path), []byte(want)}, file, info); err != nil {
		return fmt.Errorf("published HostAgent document %s: %w", filepath.Base(path), err)
	}

	return nil
}

func expectedStagedManifest(state string, in Input) agent.Manifest {
	records := make(map[string]agent.Entry, len(in.Images))
	for _, image := range in.Images {
		records["/host-state/images/"+image.Name] = agent.Entry{
			Path: filepath.Join(state, "images", image.Name), SHA256: image.SHA256,
		}
	}

	return agent.Manifest{
		Images:   records,
		Firmware: agent.Entry{Path: filepath.Join(state, "firmware", "CLOUDHV.fd"), SHA256: in.FirmwareSHA256},
	}
}
