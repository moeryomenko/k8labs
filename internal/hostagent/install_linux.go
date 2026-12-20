//go:build linux

package hostagent

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"syscall"
	"time"

	"golang.org/x/sys/unix"

	"github.com/moeryomenko/k8labs/internal/agent"
)

// FilesystemInputs describes explicitly owned paths and pre-approved artifact
// inputs. The supplied guard must bind the artifact digests to an independently
// approved inventory, not merely trust these fields. Key bytes are sensitive
// and must not be logged.
type FilesystemInputs struct {
	Quadlet               agent.QuadletInputs
	Lock                  []byte
	TLS                   Certificates
	SSHPrivate, SSHPublic []byte
	Artifacts             Input
	SocketRoot            string
	ReleaseProxyImage     string
	Clock                 func() time.Time
}

// FilesystemBackend is a concrete fenced install adapter. It is not registered
// for live CLI dispatch. Partial failures are not rolled back; the owning
// supervisor must inspect and reconcile them before attempting another install.
type FilesystemBackend struct {
	inputs FilesystemInputs
	guard  UnitGuard
}

// Close clears the backend's private key copies. It must not run concurrently
// with an install operation.
func (b *FilesystemBackend) Close() {
	clear(b.inputs.TLS.CAKey)
	clear(b.inputs.TLS.ServerKey)
	clear(b.inputs.TLS.ManagerKey)
	clear(b.inputs.SSHPrivate)
}

func NewFilesystemBackend(inputs FilesystemInputs, guard UnitGuard) (*FilesystemBackend, error) {
	if guard == nil || inputs.Clock == nil {
		return nil, errors.New("owned-unit guard and clock required")
	}

	image, err := LockedImage(inputs.Lock)
	if err != nil {
		return nil, err
	}

	if image != inputs.Quadlet.Image {
		return nil, errors.New("provider image differs from lock")
	}

	if err := validateSSHKey(inputs.SSHPrivate, inputs.SSHPublic); err != nil {
		return nil, err
	}

	if inputs.SocketRoot == "" {
		inputs.SocketRoot = inputs.Quadlet.SocketRoot
		if inputs.SocketRoot == "" {
			inputs.SocketRoot = DefaultSocketRoot
		}
	}

	if inputs.Quadlet.SocketRoot != "" && inputs.Quadlet.SocketRoot != inputs.SocketRoot {
		return nil, errors.New("HostAgent socket root differs from unit")
	}

	inputs.Quadlet.SocketRoot = inputs.SocketRoot

	inputs.TLS = Certificates{
		CACert:      bytes.Clone(inputs.TLS.CACert),
		CAKey:       bytes.Clone(inputs.TLS.CAKey),
		ServerCert:  bytes.Clone(inputs.TLS.ServerCert),
		ServerKey:   bytes.Clone(inputs.TLS.ServerKey),
		ManagerCert: bytes.Clone(inputs.TLS.ManagerCert),
		ManagerKey:  bytes.Clone(inputs.TLS.ManagerKey),
	}
	inputs.SSHPrivate, inputs.SSHPublic = bytes.Clone(inputs.SSHPrivate), bytes.Clone(inputs.SSHPublic)
	inputs.Artifacts.Images = append([]Image(nil), inputs.Artifacts.Images...)

	return &FilesystemBackend{inputs: inputs, guard: guard}, nil
}

func (b *FilesystemBackend) Check(ctx context.Context, plan InstallPlan) error {
	if err := ctx.Err(); err != nil {
		return err
	}

	quadlet := b.inputs.Quadlet
	quadlet.Address = plan.Address

	unit, err := agent.RenderQuadlet(quadlet)
	if err != nil || unit != plan.Unit {
		return errors.New("install plan differs from owned target")
	}

	if err := VerifyCertificates(b.inputs.TLS, plan.Address, b.inputs.Clock()); err != nil {
		return err
	}

	if err := checkPrivateParent(quadlet.Root); err != nil {
		return err
	}

	if err := checkPrivateParent(quadlet.UnitDir); err != nil {
		return err
	}

	if quadlet.VMUnitDir != "" {
		if err := checkPrivateParent(quadlet.VMUnitDir); err != nil {
			return err
		}
	}

	return b.guard.Check(ctx, plan)
}

type filesystemFence struct {
	backend *FilesystemBackend
	plan    InstallPlan
}

func (f filesystemFence) Check(ctx context.Context) error { return f.backend.Check(ctx, f.plan) }

func (b *FilesystemBackend) Credentials(ctx context.Context, plan InstallPlan) error {
	fence := filesystemFence{backend: b, plan: plan}
	if _, err := PublishCredentials(ctx, b.inputs.Quadlet.Root, b.inputs.TLS, plan.Address, b.inputs.Clock(), fence); err != nil {
		return err
	}

	_, err := PublishSSHKey(ctx, b.inputs.Quadlet.Root, b.inputs.SSHPrivate, b.inputs.SSHPublic, fence)

	return err
}

func (b *FilesystemBackend) Stage(ctx context.Context, plan InstallPlan) error {
	_, err := Stage(ctx, b.inputs.Quadlet.Root, b.inputs.Artifacts, filesystemFence{backend: b, plan: plan})
	return err
}

func (b *FilesystemBackend) Publish(ctx context.Context, plan InstallPlan) error {
	if err := b.Check(ctx, plan); err != nil {
		return err
	}

	return publishQuadlet(b, ctx, plan)
}

func publishQuadlet(b *FilesystemBackend, ctx context.Context, plan InstallPlan) error {
	root := b.inputs.Quadlet.Root

	fd, err := unix.Open(root, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_CLOEXEC|unix.O_NOFOLLOW, 0)
	if err != nil {
		return err
	}

	defer func() { _ = unix.Close(fd) }()

	if _, err := checkPublished(fd, "tls", b.inputs.TLS); err != nil {
		return err
	}

	if _, err := checkPrivateDirectory(fd, "ssh", []credentialFile{{"id_ed25519", b.inputs.SSHPrivate}, {"id_ed25519.pub", b.inputs.SSHPublic}}); err != nil {
		return err
	}

	if err := agent.VerifyStaged(ctx, filepath.Join(root, "state")); err != nil {
		return err
	}

	unitPath := filepath.Join(b.inputs.Quadlet.UnitDir, "k8labs-hypervisor-agent.container")
	for _, target := range []string{unitPath, filepath.Join(root, settingsFileName)} {
		if _, err := os.Lstat(target); !errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("publication target must be absent: %s", target)
		}
	}

	settings := b.settingsDocument(plan, unitPath)

	fence := filesystemFence{backend: b, plan: plan}
	if err := publishPrivateFile(ctx, b.inputs.Quadlet.UnitDir, filepath.Base(unitPath), []byte(plan.Unit), fence); err != nil {
		return err
	}

	if err := publishPrivateFile(ctx, root, settingsFileName, []byte(settings.Render()), fence); err != nil {
		return fmt.Errorf("unit published; settings require reconciliation: %w", err)
	}

	return nil
}

func (b *FilesystemBackend) settingsDocument(plan InstallPlan, unitPath string) AgentSettings {
	root := b.inputs.Quadlet.Root

	return AgentSettings{
		AgentAddress:      plan.Address,
		ServerName:        agent.HostAgentServerName,
		ManagerIdentity:   agent.ManagerIdentity,
		Unit:              unitPath,
		TLSDir:            filepath.Join(root, "tls"),
		SSHPublicKey:      filepath.Join(root, "ssh", "id_ed25519.pub"),
		ReleaseProxyImage: b.inputs.ReleaseProxyImage,
		SocketRoot:        b.inputs.SocketRoot,
	}
}

func publishPrivateFile(ctx context.Context, parent, target string, raw []byte, fence Fence) error {
	if err := validatePublicationTarget(ctx, parent, target, fence); err != nil {
		return err
	}

	fd, root, err := openPublicationParent(parent)
	if err != nil {
		return err
	}

	defer func() { _ = unix.Close(fd) }()
	defer func() { _ = root.Close() }()

	if err := rejectPendingRotation(fd); err != nil {
		return err
	}

	temp, err := writePublicationTemp(root, raw)
	if err != nil {
		return err
	}

	defer func() { _ = root.Remove(temp) }()

	if err := checkPublicationFence(ctx, fence); err != nil {
		return err
	}

	if err := unix.Renameat2(fd, temp, fd, target, unix.RENAME_NOREPLACE); err != nil {
		return err
	}

	if err := unix.Fsync(fd); err != nil {
		return fmt.Errorf("file published; directory sync failed: %w", err)
	}

	return nil
}

func openPublicationParent(parent string) (int, *os.Root, error) {
	fd, err := unix.Open(parent, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_CLOEXEC|unix.O_NOFOLLOW, 0)
	if err != nil {
		return 0, nil, err
	}

	root, err := os.OpenRoot(parent)
	if err != nil {
		_ = unix.Close(fd)
		return 0, nil, err
	}

	var stat unix.Stat_t
	if err := unix.Fstat(fd, &stat); err != nil {
		_ = root.Close()
		_ = unix.Close(fd)

		return 0, nil, err
	}

	info, err := root.Stat(".")
	if err != nil {
		_ = root.Close()
		_ = unix.Close(fd)

		return 0, nil, err
	}

	actual, ok := info.Sys().(*syscall.Stat_t)
	if !ok || uint64(actual.Dev) != uint64(stat.Dev) || actual.Ino != stat.Ino {
		_ = root.Close()
		_ = unix.Close(fd)

		return 0, nil, errors.New("publication parent changed while opening")
	}

	return fd, root, nil
}

func writePublicationTemp(root *os.Root, raw []byte) (string, error) {
	var nonce [16]byte
	if _, err := rand.Read(nonce[:]); err != nil {
		return "", err
	}

	temp := ".k8labs-publish-" + hex.EncodeToString(nonce[:])
	if err := writeCredential(root, temp, raw); err != nil {
		return "", err
	}

	return temp, nil
}

func checkPublicationFence(ctx context.Context, fence Fence) error {
	if err := ctx.Err(); err != nil {
		return err
	}

	if err := fence.Check(ctx); err != nil {
		return err
	}

	return ctx.Err()
}

func validatePublicationTarget(ctx context.Context, parent, target string, fence Fence) error {
	if filepath.Base(target) != target || target == "." || target == ".." {
		return errors.New("invalid publication target")
	}

	if err := checkPrivateParent(parent); err != nil {
		return err
	}

	if err := ctx.Err(); err != nil {
		return err
	}

	if err := fence.Check(ctx); err != nil {
		return err
	}

	return nil
}
