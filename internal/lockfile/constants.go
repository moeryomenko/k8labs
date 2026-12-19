package lockfile

const (
	kubernetesLabel = "kubernetes"
)

const (
	versionKey = "version"
)

const (
	lockedPlatform            = "linux/amd64"
	artifactsGroup            = "artifacts"
	guestArtifactsGroup       = "guest_upgrade_artifacts"
	kubeletArtifactField      = "kubelet_artifact"
	controlPlaneArtifactField = "control_plane_artifact"
	criOArtifactField         = "cri_o_artifact"
	criOKey                   = "cri_o"
	kindKey                   = "kind"
	cloudHypervisorKey        = "cloud_hypervisor"
	yamlNullTag               = "!!null"
)
