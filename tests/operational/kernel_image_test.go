package operational

import (
	"strings"
	"testing"
)

func TestKernelImagePipelineContracts(t *testing.T) {
	cases := []struct {
		path     string
		required []string
	}{
		{
			"packer/base.pkr.hcl",
			[]string{
				"source      = var.kernel_rpm_source_dir",
				`destination = "/var/lib/k8labs-kernel-repo-stock"`,
				"source      = var.custom_kernel_rpm_source_dir",
				`destination = "/var/lib/k8labs-kernel-repo-custom"`,
				"scripts/04-uki.sh",
				`destination = "/root/uki-material"`,
				"var.uki_material_dir",
			},
		},
		{
			"packer/variables.pkr.hcl",
			[]string{
				`default     = "7.3.0-65.fc46"`,
				`default     = "7.3.0-k8labs"`,
				"file:///var/lib/k8labs-kernel-repo-stock",
				"file:///var/lib/k8labs-kernel-repo-custom",
				`default     = "stock"`,
				"uki_pkcs11_module",
				"/usr/lib64/pkcs11/libsofthsm2.so",
			},
		},
		{
			"packer/scripts/01-configure-system.sh",
			[]string{
				"createrepo_c",
				"prepare_kernel_repo",
				`case "${repo_url}" in`,
				`dnf_install_from_repo "${KERNEL_REPO_URL:-}"`,
				`dnf_install_from_repo "${CUSTOM_KERNEL_REPO_URL:-}" kernel-k8labs`,
				"STOCK_KERNEL_RELEASE=",
				"CUSTOM_KERNEL_RELEASE=",
				"vmlinuz-${release}",
				"stock=${STOCK_KERNEL_RELEASE}",
				"custom=${CUSTOM_KERNEL_RELEASE}",
				`stock) DEFAULT_KERNEL_RELEASE="${STOCK_KERNEL_RELEASE}"`,
				`grubby --set-default "/boot/vmlinuz-${DEFAULT_KERNEL_RELEASE}"`,
				"default=${DEFAULT_KERNEL}",
				"systemd-ukify",
				"sbsigntools",
			},
		},
		{
			"packer/scripts/04-uki.sh",
			[]string{
				"K8LABS_SB_KEY",
				`fail "K8LABS_SB_KEY is required`,
				`fail "signing certificate not found`,
				`fail "signing key not found`,
				`BOOT_DIR="${ESP_MOUNT}/EFI/BOOT"`,
				`UKI_DIR="${ESP_MOUNT}/EFI/Linux"`,
				`SYSTEMD_BOOT_SRC="/usr/lib/systemd/boot/efi/systemd-bootx64.efi"`,
				`--output "${BOOT_DIR}/BOOTX64.EFI"`,
				"loader.conf",
				`build_uki "${STOCK_KERNEL_RELEASE}" "k8labs-stock"`,
				`build_uki "${CUSTOM_KERNEL_RELEASE}" "k8labs-custom"`,
				"DEFAULT_UKI",
				`if ! mountpoint -q "${ESP_MOUNT}"`,
				`mount "${ESP_DEV}" "${ESP_MOUNT}"`,
				"findmnt -n -o SOURCE /",
				"lsblk -no PKNAME",
				`kernel_image="/boot/vmlinuz-${release}"`,
				`--kver "${release}"`,
				`--uname "${release}"`,
				"BLS_ENTRY",
				`loader/entries/*-"${release}".conf`,
				"sed -n 's/^options",
				"pkcs11:*",
				"--signing-engine pkcs11",
				"PKCS11_MODULE_PATH",
				"uki-material/tokens",
				"/root/uki-material/cert.pem",
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.path, func(t *testing.T) {
			source := string(readInput(t, tc.path))
			for _, required := range tc.required {
				if !strings.Contains(source, required) {
					t.Errorf("missing %q", required)
				}
			}

			if tc.path == "packer/scripts/04-uki.sh" {
				if strings.Count(source, "sbverify --cert") < 2 || strings.Count(source, "|| fail") < 2 {
					t.Error("signature checks missing")
				}

				if strings.LastIndex(source, "sync") < strings.Index(source, "sbverify --cert") {
					t.Error("sync missing after signature verification")
				}
			}
		})
	}
}
