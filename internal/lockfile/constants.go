package lockfile

const (
	kubernetesLabel = "kubernetes"
)

const (
	versionKey = "version"
)

const (
	yamlStringTag             = "!!str"
	yamlMergeTag              = "!!merge"
	yamlNullText              = "null"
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

const (
	idKey            = "id"
	cachePathKey     = "cache_path"
	sha256Key        = "sha256"
	urlKey           = "url"
	referenceKey     = "reference"
	platformKey      = "platform"
	componentKey     = "component"
	fedoraKey        = "fedora"
	releaseKey       = "release"
	kernelKey        = "kernel"
	crunKey          = "crun"
	cniPluginsKey    = "cni_plugins"
	ciliumKey        = "cilium"
	gatewayAPIKey    = "gateway_api"
	clusterAPIKey    = "cluster_api"
	certManagerKey   = "cert_manager"
	manifestKey      = "manifest"
	providerKey      = "cluster_api_hypervisor"
	sourceKey        = "source"
	imageKey         = "image"
	ociImagesKey     = "oci_images"
	upgradeMatrixKey = "kubernetes_upgrade_matrix"
	nodeImageKey     = "node_image"
	packerKey        = "packer"
	systemdExtKey    = "systemd_ext"
	repositoryKey    = "repository"
	commitKey        = "commit"
	statusKey        = "status"
)

const (
	policyKey      = "policy"
	offlineModeKey = "offline_mode"
	stockKey       = "stock"
	customKey      = "custom"
	rpmsKey        = "rpms"
	imagesKey      = "images"
	pluginsKey     = "plugins"
)
