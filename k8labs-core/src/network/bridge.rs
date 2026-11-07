//! The workload bridge: link, address, NAT rules, and the attachments it
//! holds.
//!
//! Every mutation is rendered as an exact command line by the functions in this
//! module before it runs, so the bridge a command creates is assertable in a
//! unit test and identical on a real host:
//!
//! ```text
//! ip link add <bridge> type bridge
//! ip addr add <gateway>/<prefix> dev <bridge>
//! ip link set <bridge> up
//! ip link delete <bridge> type bridge
//! nft add table inet <table>
//! nft 'add chain inet <table> postrouting { type nat hook postrouting priority 100 ; }'
//! nft add rule inet <table> postrouting ip saddr <cidr> oifname <wan> masquerade
//! nft delete table inet <table>
//! ```
//!
//! Creating a link, assigning an address, and loading an nftables table all
//! require `CAP_NET_ADMIN`, so those verbs are documented as root-only and are
//! covered here by argv and state-machine tests rather than against the host.

use std::fs;
use std::net::Ipv4Addr;
use std::path::{Path, PathBuf};

use tracing::{debug, warn};

use crate::config::NetworkConfig;
use crate::error::{Error, IoOp};
use crate::exec::CommandSpec;

use super::CommandRunner;

/// nftables firewall family the NAT table lives in.
pub const NFT_FAMILY: &str = "inet";
/// Chain holding the masquerade rule.
pub const NFT_CHAIN: &str = "postrouting";
/// Priority the NAT chain hooks at; 100 is `nf_ip_postrouting`.
pub const NFT_PRIORITY: &str = "100";
/// `ip` program used for link and address management.
pub const IP_PROGRAM: &str = "ip";
/// `nft` program used for the NAT table.
pub const NFT_PROGRAM: &str = "nft";

/// One bridge, its addressing, and its NAT table.
#[derive(Debug, Clone, PartialEq, Eq)]
pub struct BridgeSpec {
    /// Interface name, at most 15 bytes.
    pub name: String,
    /// IPv4 CIDR assigned to the bridge.
    pub cidr: String,
    /// Gateway address, which must be inside `cidr`.
    pub gateway: Ipv4Addr,
    /// nftables table carrying the NAT rules; empty disables NAT.
    pub nat_table: String,
    /// WAN interface NAT masquerades to, discovered when unset.
    pub wan_interface: Option<String>,
}

impl BridgeSpec {
    /// Derive the bridge from the cluster's network configuration.
    ///
    /// # Errors
    ///
    /// Returns [`Error::Network`] when the CIDR is not an IPv4 network the
    /// gateway falls inside.
    pub fn from_config(network: &NetworkConfig) -> Result<Self, Error> {
        let prefix = cidr_prefix(&network.cidr).ok_or_else(|| {
            Error::Network(format!(
                "network.cidr {:?} is not an IPv4 CIDR",
                network.cidr
            ))
        })?;
        if !contains(network.cidr.as_str(), prefix, network.gateway) {
            return Err(Error::Network(format!(
                "network.gateway {} is outside {}",
                network.gateway, network.cidr
            )));
        }
        Ok(Self {
            name: network.bridge_name.clone(),
            cidr: network.cidr.clone(),
            gateway: network.gateway,
            nat_table: network.nat_table.clone(),
            wan_interface: network.wan_interface.clone(),
        })
    }

    /// The gateway as `a.b.c.d/len`, the form `ip addr add` takes.
    #[must_use]
    pub fn gateway_cidr(&self) -> String {
        format!("{}/{}", self.gateway, cidr_prefix(&self.cidr).unwrap_or(24))
    }

    /// The prefix length of `cidr`.
    #[must_use]
    pub fn prefix(&self) -> u8 {
        cidr_prefix(&self.cidr).unwrap_or(24)
    }

    /// Whether NAT rules are configured.
    #[must_use]
    pub fn nat_enabled(&self) -> bool {
        !self.nat_table.trim().is_empty()
    }

    /// The `ip link add` argv.
    #[must_use]
    pub fn link_add_args(&self) -> Vec<String> {
        strings(["link", "add", &self.name, "type", "bridge"])
    }

    /// The `ip addr add` argv.
    #[must_use]
    pub fn addr_add_args(&self) -> Vec<String> {
        strings(["addr", "add", &self.gateway_cidr(), "dev", &self.name])
    }

    /// The `ip link set <bridge> up` argv.
    #[must_use]
    pub fn link_up_args(&self) -> Vec<String> {
        strings(["link", "set", &self.name, "up"])
    }

    /// The `ip link delete <bridge> type bridge` argv.
    #[must_use]
    pub fn link_delete_args(&self) -> Vec<String> {
        strings(["link", "delete", &self.name, "type", "bridge"])
    }

    /// The `ip link show <bridge>` argv used to detect the bridge.
    #[must_use]
    pub fn link_show_args(&self) -> Vec<String> {
        strings(["link", "show", &self.name])
    }

    /// The nftables argv that creates the table and its NAT chain.
    #[must_use]
    pub fn nat_table_args(&self) -> Vec<String> {
        strings([
            "add",
            "table",
            NFT_FAMILY,
            &self.nat_table,
            ";",
            "add",
            "chain",
            NFT_FAMILY,
            &self.nat_table,
            NFT_CHAIN,
            "{",
            "type",
            "nat",
            "hook",
            "postrouting",
            "priority",
            NFT_PRIORITY,
            ";",
            "}",
        ])
    }

    /// The nftables argv that adds the masquerade rule for `wan`.
    #[must_use]
    pub fn nat_rule_args(&self, wan: &str) -> Vec<String> {
        strings([
            "add",
            "rule",
            NFT_FAMILY,
            &self.nat_table,
            NFT_CHAIN,
            "ip",
            "saddr",
            &self.cidr,
            "oifname",
            wan,
            "masquerade",
        ])
    }

    /// The nftables argv that deletes the table.
    #[must_use]
    pub fn nat_delete_args(&self) -> Vec<String> {
        strings(["delete", "table", NFT_FAMILY, &self.nat_table])
    }
}

impl std::fmt::Display for BridgeSpec {
    fn fmt(&self, formatter: &mut std::fmt::Formatter<'_>) -> std::fmt::Result {
        write!(formatter, "{} ({})", self.name, self.gateway_cidr())
    }
}

/// Bridge membership read from `/sys/class/net/<bridge>/brif`.
#[derive(Debug, Clone, PartialEq, Eq)]
pub struct BridgeAttachments {
    /// The bridge the attachments were read from.
    pub bridge: String,
    /// Member interfaces, sorted.
    pub members: Vec<String>,
    /// Where the members came from, for diagnostics.
    pub source: PathBuf,
    /// Whether `/sys/class/net/<bridge>` exists, i.e. whether the bridge is
    /// visible through sysfs in this namespace.
    pub directory_exists: bool,
}

impl BridgeAttachments {
    /// Whether any interface is attached.
    #[must_use]
    pub fn is_empty(&self) -> bool {
        self.members.is_empty()
    }
}

/// Read the members of `bridge` from sysfs.
///
/// # Errors
///
/// Returns [`Error::Io`] when the attribute exists but cannot be read.
pub fn read_attachments(bridge: &str, sys_class_net: &Path) -> Result<BridgeAttachments, Error> {
    let source = sys_class_net.join(bridge).join("brif");
    let mut members = Vec::new();
    match fs::read_dir(&source) {
        Ok(entries) => {
            for entry in entries {
                let entry = entry.map_err(|error| Error::io(IoOp::Read, &source, error))?;
                members.push(entry.file_name().to_string_lossy().into_owned());
            }
        }
        Err(error) if error.kind() == std::io::ErrorKind::NotFound => {}
        Err(error) => return Err(Error::io(IoOp::Read, &source, error)),
    }
    members.sort();
    let directory_exists = sys_class_net.join(bridge).is_dir();
    Ok(BridgeAttachments {
        bridge: bridge.to_string(),
        members,
        source,
        directory_exists,
    })
}

/// The interface carrying the default route, discovered when the
/// configuration does not name one.
///
/// # Errors
///
/// Returns [`Error::Network`] when no default route exists, because NAT
/// without a WAN interface would silently drop VM traffic.
pub fn discover_wan(runner: &dyn CommandRunner) -> Result<String, Error> {
    let output = runner
        .output(&spec(IP_PROGRAM, &strings(["route", "show", "default"])))
        .map_err(|error| Error::Network(format!("failed to read the default route: {error}")))?;
    parse_default_interface(&output).ok_or_else(|| {
        Error::Network(
            "no default route found; set clusters.<name>.network.wan_interface to name the \
             NAT egress interface"
                .to_string(),
        )
    })
}

/// Whether an `ip` failure means the device does not exist.
fn device_missing(message: &str) -> bool {
    message.contains("Device does not exist") || message.contains("Cannot find device")
}

/// The interface names in `ip link show master <bridge>` output.
///
/// Each member is printed as `N: <name>@<peer>: <FLAGS> master <bridge> ...`, so
/// the name is the token after the index colon, up to any `@` peer suffix.
#[must_use]
pub fn parse_attachment_listing(listing: &str) -> Vec<String> {
    listing
        .lines()
        .filter_map(|line| {
            let (_, rest) = line.trim_start().split_once(": ")?;
            let name = rest.split('@').next()?.split(':').next()?.trim();
            (!name.is_empty() && !name.starts_with("master ")).then(|| name.to_string())
        })
        .collect()
}

/// Extract the device from `ip route show default` output.
#[must_use]
pub fn parse_default_interface(routes: &str) -> Option<String> {
    for line in routes.lines() {
        let mut tokens = line.split_whitespace();
        while let Some(token) = tokens.next() {
            if token == "dev" {
                if let Some(device) = tokens.next() {
                    return Some(device.to_string());
                }
            }
        }
    }
    None
}

/// What [`Bridge::ensure`] observed.
#[derive(Debug, Clone, Copy, PartialEq, Eq)]
pub enum BridgeState {
    /// The bridge did not exist and was created.
    Created,
    /// The bridge existed with the gateway assigned.
    Present,
    /// The bridge existed and its address was added or fixed.
    Reconciled,
}

/// Create, inspect, and remove the workload bridge.
#[derive(Debug, Clone, PartialEq, Eq)]
pub struct Bridge {
    spec: BridgeSpec,
    sys_class_net: PathBuf,
}

impl Bridge {
    /// A bridge managed through sysfs under `/sys/class/net`.
    #[must_use]
    pub fn new(spec: BridgeSpec) -> Self {
        Self {
            spec,
            sys_class_net: PathBuf::from("/sys/class/net"),
        }
    }

    /// Read bridge membership from a different sysfs root, as tests do.
    #[must_use]
    pub fn with_sys_class_net(mut self, root: impl Into<PathBuf>) -> Self {
        self.sys_class_net = root.into();
        self
    }

    /// The bridge specification.
    #[must_use]
    pub fn spec(&self) -> &BridgeSpec {
        &self.spec
    }

    /// Whether the bridge interface exists.
    #[must_use]
    pub fn exists(&self) -> bool {
        self.sys_class_net.join(&self.spec.name).is_dir()
    }

    /// The interfaces currently attached to the bridge.
    ///
    /// `/sys/class/net` is read first because it is the cheapest source and it
    /// never touches the network stack. It is not namespaced, though, so a
    /// bridge created in another network namespace (a test or a container) is
    /// invisible there; in that case the members are read from
    /// `ip link show master <bridge>`, which sees the caller's namespace.
    ///
    /// # Errors
    ///
    /// Returns [`Error::Io`] when sysfs cannot be read, and [`Error::Exec`]
    /// when the `ip` fallback fails.
    pub fn attachments_with(&self, runner: &dyn CommandRunner) -> Result<BridgeAttachments, Error> {
        let attachments = read_attachments(&self.spec.name, &self.sys_class_net)?;
        if attachments.directory_exists {
            return Ok(attachments);
        }
        let args = strings(["link", "show", "master", &self.spec.name]);
        let listing = match runner.output(&spec(IP_PROGRAM, &args)) {
            Ok(listing) => listing,
            // `ip link show master <name>` fails when the bridge does not
            // exist; an absent bridge has no members.
            Err(error) if device_missing(&error.to_string()) => String::new(),
            Err(error) => return Err(error),
        };
        let mut members: Vec<String> = parse_attachment_listing(&listing)
            .into_iter()
            .filter(|member| !member.is_empty())
            .collect();
        members.sort();
        Ok(BridgeAttachments {
            bridge: self.spec.name.clone(),
            members,
            source: PathBuf::from(format!("ip link show master {}", self.spec.name)),
            directory_exists: false,
        })
    }

    /// Bring the bridge up with its gateway address and NAT table.
    ///
    /// # Errors
    ///
    /// Returns [`Error::Network`] when NAT is configured but no WAN interface
    /// can be named, and [`Error::Exec`] when an `ip` or `nft` invocation fails
    /// (normally because the caller lacks `CAP_NET_ADMIN`).
    pub fn ensure(&self, runner: &dyn CommandRunner, force: bool) -> Result<BridgeState, Error> {
        let attachments = self.attachments_with(runner)?;
        let existed = attachments.directory_exists || !attachments.members.is_empty();
        // An attached interface means the segment is live: `ip link add` would
        // fail on the existing link, so it is brought up and reconciled
        // instead of being recreated under running VMs.
        let attached = !attachments.is_empty();
        let mut created = false;
        if existed && force && !attached {
            debug!(bridge = %self.spec, "recreating the bridge");
            self.remove(runner)?;
        }
        if !existed || (force && !attached) {
            runner.run(&spec(IP_PROGRAM, &self.spec.link_add_args()))?;
            created = true;
        }
        let mut state = if created && !existed {
            BridgeState::Created
        } else {
            BridgeState::Present
        };
        runner.run(&spec(IP_PROGRAM, &self.spec.link_up_args()))?;
        // `ip addr add` fails with EEXIST when the address is already assigned,
        // which is the steady state on a second run.
        let address_spec = spec(IP_PROGRAM, &self.spec.addr_add_args());
        match runner.run(&address_spec) {
            Ok(()) => {
                if state == BridgeState::Present {
                    state = BridgeState::Reconciled;
                }
            }
            Err(error) => {
                let already_assigned = error.to_string().contains("File exists")
                    || error.to_string().contains("RTNETLINK answers: File exists");
                if !already_assigned {
                    return Err(error);
                }
                debug!(bridge = %self.spec, "gateway address already assigned");
            }
        }
        if self.spec.nat_enabled() {
            let wan = match &self.spec.wan_interface {
                Some(wan) => wan.clone(),
                None => discover_wan(runner)?,
            };
            // A second run finds the table present; `nft list` succeeding is
            // the signal to skip creation instead of treating EEXIST as fatal.
            if !self.nat_table_exists(runner) {
                runner.run(&spec(NFT_PROGRAM, &self.spec.nat_table_args()))?;
            }
            runner.run(&spec(NFT_PROGRAM, &self.spec.nat_rule_args(&wan)))?;
            debug!(bridge = %self.spec, wan, "NAT rules installed");
        }
        Ok(state)
    }

    /// Whether the configured nftables table exists.
    fn nat_table_exists(&self, runner: &dyn CommandRunner) -> bool {
        let args = strings(["list", "table", NFT_FAMILY, &self.spec.nat_table]);
        runner.output(&spec(NFT_PROGRAM, &args)).is_ok()
    }

    /// Remove the NAT table and the bridge link.
    ///
    /// # Errors
    ///
    /// Returns [`Error::Exec`] when an `ip` or `nft` invocation fails.
    pub fn remove(&self, runner: &dyn CommandRunner) -> Result<(), Error> {
        if self.spec.nat_enabled() {
            let spec = spec(NFT_PROGRAM, &self.spec.nat_delete_args());
            match runner.run(&spec) {
                Ok(()) => {}
                // Removing a table that was never created is the desired end
                // state, so a missing table is not an error.
                Err(error) if table_already_absent(&error.to_string()) => {
                    debug!(bridge = %self.spec, "NAT table already absent");
                }
                Err(error) => return Err(error),
            }
        }
        // Deletion is attempted unconditionally: `/sys/class/net` does not
        // reflect bridges created in another network namespace, and a bridge
        // that is already gone is the desired end state.
        match runner.run(&spec(IP_PROGRAM, &self.spec.link_delete_args())) {
            Ok(()) => {}
            Err(error) if device_missing(&error.to_string()) => {
                debug!(bridge = %self.spec, "bridge already absent");
            }
            Err(error) => return Err(error),
        }
        Ok(())
    }
}

/// The gateway and link state reported by `network status`.
#[derive(Debug, Clone, PartialEq, Eq)]
pub struct BridgeStatus {
    /// The bridge name.
    pub bridge: String,
    /// Whether the interface exists.
    pub present: bool,
    /// The gateway address with its prefix.
    pub gateway: String,
    /// Interfaces attached to the bridge.
    pub members: Vec<String>,
    /// Whether the nftables table exists.
    pub nat: bool,
}

impl Bridge {
    /// Inspect the bridge without changing it.
    ///
    /// # Errors
    ///
    /// Returns [`Error::Io`] when sysfs cannot be read.
    pub fn status(&self, runner: &dyn CommandRunner) -> Result<BridgeStatus, Error> {
        let attachments = self.attachments_with(runner)?;
        Ok(BridgeStatus {
            bridge: self.spec.name.clone(),
            present: attachments.directory_exists || !attachments.members.is_empty(),
            gateway: self.spec.gateway_cidr(),
            members: attachments.members,
            nat: self.spec.nat_enabled() && self.nat_table_exists(runner),
        })
    }
}

/// Refuse a destructive teardown while interfaces are still attached.
///
/// `--force` bypasses this check at the caller, so the function only answers
/// whether the bridge is detachable.
///
/// # Errors
///
/// Returns [`Error::Network`] listing the attached interfaces.
pub fn require_detachable(attachments: &BridgeAttachments) -> Result<(), Error> {
    if attachments.is_empty() {
        return Ok(());
    }
    warn!(
        bridge = %attachments.bridge,
        members = ?attachments.members,
        "refusing to remove a bridge with attached interfaces"
    );
    Err(Error::Network(format!(
        "bridge {} still has {} attached interface(s): {}; stop the workload VMs or pass --force",
        attachments.bridge,
        attachments.members.len(),
        attachments.members.join(", ")
    )))
}

/// Whether a failed `nft delete table` means the table does not exist.
///
/// `nft` reports a missing table either as `No such file or directory` or, when
/// the caller may not even inspect netfilter, as `Operation not permitted`.
/// Both leave the host in the desired end state, so neither fails a teardown.
fn table_already_absent(message: &str) -> bool {
    message.contains("No such file or directory") || message.contains("Operation not permitted")
}

/// The prefix length of an IPv4 CIDR string.
fn cidr_prefix(cidr: &str) -> Option<u8> {
    let (address, prefix) = cidr.split_once('/')?;
    address.parse::<Ipv4Addr>().ok()?;
    let prefix: u8 = prefix.parse().ok()?;
    (prefix <= 32).then_some(prefix)
}

/// Whether `address` falls inside `cidr/prefix`.
fn contains(cidr: &str, prefix: u8, address: Ipv4Addr) -> bool {
    let Some((network, _)) = cidr.split_once('/') else {
        return false;
    };
    let Ok(network) = network.parse::<Ipv4Addr>() else {
        return false;
    };
    let mask = if prefix == 0 {
        0
    } else {
        u32::MAX << (32 - u32::from(prefix))
    };
    u32::from(network) & mask == u32::from(address) & mask
}

fn strings<const N: usize>(values: [&str; N]) -> Vec<String> {
    values.into_iter().map(str::to_string).collect()
}

/// Render `program` with `args`.
fn spec(program: &str, args: &[String]) -> CommandSpec {
    CommandSpec::new(
        program,
        args.iter()
            .map(std::ffi::OsString::from)
            .collect::<Vec<_>>(),
    )
}

#[cfg(test)]
mod tests;
