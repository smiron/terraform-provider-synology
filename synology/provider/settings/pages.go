package settings

import (
	"errors"
	"fmt"
	"regexp"
	"strings"

	"github.com/hashicorp/terraform-plugin-framework-validators/stringvalidator"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/types"
)

// The pages, grouped by where they are in DSM. Each attribute's text is
// DSM's own label for the setting where it has one; the DSM key or keys and
// the codes behind an enum come from DSM 7.4.1: its answers and its UI code.

func portCodec(key string) intCodec {
	lo, hi := between(1, 65535)
	return intCodec{at: at(key), lo: lo, hi: hi}
}

func flagOf(key string) boolCodec   { return boolCodec{at: at(key)} }
func textOf(key string) stringCodec { return stringCodec{at: at(key)} }
func atLeast(key string, lo int64) intCodec {
	return intCodec{at: at(key), lo: &lo}
}

// pages lists every page with a resource of its own.
var pages = []page{
	// --- File Services -------------------------------------------------------
	{
		name:  "smb",
		where: "Control Panel > File Services > SMB",
		api:   "SYNO.Core.FileServ.SMB", version: 3,
		// DSM refuses a write without it (error 2001).
		carry: []string{"enable_samba"},
		fields: []field{
			{"enabled", "Enable SMB service.", flagOf("enable_samba")},
			{"workgroup", "Workgroup.", textOf("workgroup")},
			{
				"min_protocol",
				"Minimum SMB protocol.",
				enumCodec{at("smb_min_protocol"), smbProtocols},
			},
			{
				"max_protocol",
				"Maximum SMB protocol.",
				enumCodec{at("smb_max_protocol"), smbProtocols},
			},
			{
				"transport_encryption",
				"Transport encryption mode: off, as each client asks, or required.",
				enumCodec{at("smb_encrypt_transport"), []choice{
					{"disabled", 0}, {"client_defined", 1}, {"required", 2},
				}},
			},
			{
				"server_signing",
				"Server signing: off for SMB1 only, as each client asks, or required.",
				enumCodec{at("enable_server_signing"), []choice{
					{"disabled_for_smb1", 0}, {"client_defined", 1}, {"required", 2},
				}},
			},
			{"ntlmv1_auth", "Enable NTLMv1 authentication.", flagOf("enable_ntlmv1_auth")},
			{"opportunistic_locking", "Enable Opportunistic Locking.", flagOf("enable_op_lock")},
			{"smb2_leases", "Enable SMB2 file leasing.", flagOf("enable_smb2_leases")},
			{
				"durable_handles",
				"Enable SMB durable handles (cross-protocol file locking is then disabled).",
				flagOf("enable_durable_handles"),
			},
			{"multichannel", "Enable SMB3 Multichannel.", flagOf("enable_multichannel")},
			{
				"local_master_browser",
				"Enable Local Master Browser.",
				flagOf("enable_local_master_browser"),
			},
			{
				"hide_unreadable_shares",
				"Hide shared folders from users without permission.",
				flagOf("enable_access_based_share_enum"),
			},
			{
				"symlinks_within_shares",
				"Allow symbolic links within shared folders.",
				flagOf("enable_symlink"),
			},
			{
				"symlinks_across_shares",
				"Allow symbolic links across shared folders.",
				flagOf("enable_widelink"),
			},
			{"dfs", "Enable the DFS aggregation portal.", flagOf("enable_msdfs")},
			{"wins_server", "WINS server.", textOf("wins")},
			{
				"smb3_directory_leasing",
				"Enable SMB3 directory leasing. Its scope is sent with it, since DSM otherwise resets it.",
				withCodec{
					flagOf("enable_smb3_directory_leasing"),
					at("smb3_directory_leasing_scope"),
				},
			},
			{
				"smb3_directory_leasing_scope",
				"Where SMB3 directory leasing applies: `home_only` or `all`.",
				enumCodec{
					at("smb3_directory_leasing_scope"),
					[]choice{{"home_only", "home_only"}, {"all", "all"}},
				},
			},
			{
				"veto_files_enabled",
				"Hide and block the files that match veto_files.",
				flagOf("enable_vetofile"),
			},
			{
				"veto_files",
				"Patterns of the files to veto, such as `*.tmp` or `Thumbs.db`. DSM keeps the patterns it has " +
					"when given none: to stop vetoing files, set veto_files_enabled to false.",
				slashListCodec{at("vetofile")},
			},
			{
				"delete_veto_files",
				"Allow deleting a folder that holds vetoed files, deleting them with it. Needs veto_files_enabled.",
				flagOf("enable_delete_vetofiles"),
			},
			{
				"mac_character_mapping",
				"Map characters macOS allows and Windows does not, so that macOS clients can use such file names.",
				flagOf("enable_syno_catia"),
			},
			{
				"mac_fruit_locking",
				"Enable file locking for macOS clients (vfs_fruit).",
				flagOf("enable_fruit_locking"),
			},
			{
				"async_read",
				"Enable asynchronous read. SMB3 Multichannel needs it.",
				flagOf("enable_aio_read"),
			},
			{
				"strict_sync",
				"Write data to disk at each client's request (strict sync).",
				flagOf("enable_strict_sync"),
			},
			{
				"strict_allocate_disabled",
				"Do not reserve disk space for a file when a client writes it.",
				flagOf("disable_strict_allocate"),
			},
			{"directory_sort", "Sort directory listings.", flagOf("enable_dirsort")},
			{"wildcard_search", "Enable wildcard search.", flagOf("syno_wildcard_search")},
			{"change_notify", "Notify clients of changes to files.", flagOf("enable_synotify")},
			{"debug_log", "Enable debug logging.", flagOf("enable_enhance_log")},
			{
				"performance_chart",
				"Collect SMB performance data for Resource Monitor.",
				flagOf("enable_perf_chart"),
			},
			{
				"reset_on_zero_vc",
				"Close a client's other connections when it connects again (reset on zero VC).",
				flagOf("enable_reset_on_zero_vc"),
			},
			{
				"previous_versions_disabled",
				"Hide Previous Versions from Windows clients.",
				flagOf("disable_shadow_copy"),
			},
			{
				"apply_default_umask",
				"Apply the default UNIX permission mask.",
				flagOf("enable_mask"),
			},
		},
	},
	{
		name:  "nfs",
		where: "Control Panel > File Services > NFS",
		api:   "SYNO.Core.FileServ.NFS", version: 3,
		// DSM refuses a write without it (error 2301).
		carry: []string{"enable_nfs"},
		fields: []field{
			{"enabled", "Enable NFS service.", flagOf("enable_nfs")},
			{"max_protocol", "Maximum NFS protocol.", nfsMaxProtocol},
			{"nfsv4_domain", "NFSv4 domain.", textOf("nfs_v4_domain")},
		},
	},
	{
		name:  "afp",
		where: "Control Panel > File Services > AFP",
		api:   "SYNO.Core.FileServ.AFP", version: 2,
		// DSM refuses a write without it (error 2101).
		carry: []string{"enable_afp"},
		fields: []field{
			{"enabled", "Enable AFP service.", flagOf("enable_afp")},
			{
				"quick_disconnect",
				"Close a connection at once when its client goes away.",
				flagOf("enable_disconnect_quick"),
			},
			{
				"apply_default_umask",
				"Apply the default UNIX permission mask to new files.",
				flagOf("enable_umask"),
			},
		},
	},
	{
		name:  "ftp",
		where: "Control Panel > File Services > FTP",
		api:   "SYNO.Core.FileServ.FTP", version: 3,
		// DSM refuses a write without them (error 1901).
		carry: []string{"enable_ftp", "enable_ftps"},
		fields: []field{
			{"enabled", "Enable FTP service (no encryption).", flagOf("enable_ftp")},
			{
				"ftps_enabled",
				"Enable FTP SSL/TLS encryption service (FTPS).",
				flagOf("enable_ftps"),
			},
			{"port", "Port number of the FTP service.", portCodec("portnum")},
			{
				"idle_timeout",
				"Seconds a connection may stay idle, 1 to 7200.",
				intCodec{at: at("timeout"), lo: ptr(1), hi: ptr(7200)},
			},
			{
				"passive_ports_custom",
				"Use passive_port_range for passive connections.",
				flagOf("custom_port_range"),
			},
			{
				"passive_port_range",
				"The ports for passive connections, as `low:high`, such as `55536:55899`. DSM keeps it while " +
					"passive_ports_custom is false.",
				stringCodec{
					at:      at("custom_port"),
					pattern: portRangePattern,
					example: "55536:55899",
				},
			},
			{
				"external_ip_enabled",
				"Report external_ip to clients in passive mode.",
				flagOf("use_ext_ip"),
			},
			{
				"external_ip",
				"The address reported in passive mode: an IPv4 address, or `default` for the WAN address DSM " +
					"detects. DSM refuses an empty one.",
				textOf("ext_ip"),
			},
			{"fxp", "Allow FXP (server-to-server transfers).", flagOf("enable_fxp")},
			{"ascii_mode", "Allow ASCII transfer mode.", flagOf("enable_ascii")},
			{
				"utf8_mode",
				"UTF-8 encoding of file names: `disabled`, `auto` or `forced`.",
				enumCodec{at("utf8_mode"), []choice{{"disabled", 0}, {"auto", 1}, {"forced", 2}}},
			},
			{
				"modify_time_standard",
				"The time zone of file times clients are told: `utc` or `local`.",
				enumCodec{at("modify_time_std"), []choice{{"utc", "utc"}, {"local", "local"}}},
			},
			{
				"max_connections_per_ip",
				"Connections allowed from one address: 0 for no limit, or 2 to 10.",
				intCodec{at: at("max_conn_per_ip"), lo: ptr(0), hi: ptr(10)},
			},
			{
				"bandwidth_limit_enabled",
				"Limit upload and download rates.",
				flagOf("enable_flow_ctrl"),
			},
			{
				"max_upload_rate",
				"Maximum upload rate in KB/s; 0 for none.",
				intCodec{at: at("maxuploadrate"), lo: ptr(0), hi: ptr(2147483647)},
			},
			{
				"max_download_rate",
				"Maximum download rate in KB/s; 0 for none.",
				intCodec{at: at("maxdownloadrate"), lo: ptr(0), hi: ptr(2147483647)},
			},
		},
	},
	{
		name:  "sftp",
		where: "Control Panel > File Services > FTP > SFTP",
		api:   "SYNO.Core.FileServ.FTP.SFTP", version: 1,
		// DSM refuses a write without them (error 1901), as its own page
		// always sends both.
		carry: []string{"enable", "portnum"},
		fields: []field{
			{"enabled", "Enable SFTP service.", flagOf("enable")},
			{"port", "Port number of the SFTP service.", portCodec("portnum")},
		},
	},
	{
		name:  "time_machine",
		where: "Control Panel > File Services > Advanced > Bonjour",
		about: "Which file services announce the NAS as a Time Machine destination.",
		api:   "SYNO.Core.FileServ.ServiceDiscovery", version: 1,
		fields: []field{
			{
				"over_smb",
				"Enable Bonjour Time Machine broadcast via SMB.",
				flagOf("enable_smb_time_machine"),
			},
			{
				"over_afp",
				"Enable Bonjour Time Machine broadcast via AFP.",
				flagOf("enable_afp_time_machine"),
			},
			{
				"shares",
				"The shared folders Macs may back up to with Time Machine. Every one must exist.",
				stringListCodec{at("time_machine_shares")},
			},
		},
	},
	{
		name:  "ws_discovery",
		where: "Control Panel > File Services > Advanced > WS-Discovery",
		about: "Lets Windows computers find the NAS in their network.",
		api:   "SYNO.Core.FileServ.ServiceDiscovery.WSTransfer", version: 1,
		fields: []field{
			{"enabled", "Enable WS-Discovery.", flagOf("enable_wstransfer")},
		},
	},
	{
		name:  "nfs_advanced",
		where: "Control Panel > File Services > NFS > Advanced Settings",
		about: "DSM takes the whole dialog in every write, so a write also sends the settings that are not " +
			"configured, as DSM has them. DSM restarts NFS when the custom ports change while it runs. The " +
			"NFSv4 domain, the packet sizes and the UNIX permissions are the same settings NFS's own page shows.",
		api:     "SYNO.Core.FileServ.NFS.AdvancedSetting",
		version: 1,
		// DSM refuses a write without the whole dialog (error 2301).
		carry: []string{
			"custom_port_enable", "statd_port", "nlm_port", "read_size", "write_size",
			"nfs_v4_domain", "unix_pri_enable",
		},
		// DSM answers custom_port_enable as 0 or 1 but refuses it back as a
		// number (error 2301).
		prepare: nfsAdvancedFlag,
		ports:   []string{"statd_port", "nlm_port"},
		fields: []field{
			{
				"custom_ports_enabled",
				"Configure custom ports for statd and nlockmgr: statd_port and nlm_port, rather than ports the " +
					"system picks. Set both ports with it.",
				flagOf("custom_port_enable"),
			},
			{
				"statd_port",
				"The statd port, used while custom_ports_enabled is true; DSM reports 0 while it has none. Not " +
					"DSM's web ports 5000 and 5001, nor the port the provider connects to, and not nlm_port.",
				servicePort("statd_port"),
			},
			{
				"nlm_port",
				"The nlockmgr port, used while custom_ports_enabled is true; DSM reports 0 while it has none. Not " +
					"DSM's web ports 5000 and 5001, nor the port the provider connects to, and not statd_port.",
				servicePort("nlm_port"),
			},
			{
				"read_size",
				"Read packet size for NFS over UDP, in bytes: 4096, 8192, 16384 or 32768.",
				intCodec{at: at("read_size"), oneOf: nfsPacketSizes},
			},
			{
				"write_size",
				"Write packet size for NFS over UDP, in bytes: 4096, 8192, 16384 or 32768.",
				intCodec{at: at("write_size"), oneOf: nfsPacketSizes},
			},
			{
				"nfsv4_domain",
				"NFSv4 domain, at most 512 characters; empty for DSM's default. It is the same setting as " +
					"`synology_settings_nfs`'s `nfsv4_domain`: set it in only one of the two.",
				stringCodec{at: at("nfs_v4_domain"), maxLen: 512},
			},
			{
				"apply_default_umask",
				"Apply the default UNIX permission mask to new files.",
				flagOf("unix_pri_enable"),
			},
		},
	},
	{
		name:  "rsync",
		where: "Control Panel > File Services > rsync",
		about: "The rsync service, through which other servers back up to this NAS. Rsync over SSH uses the " +
			"port of DSM's SSH service, which `synology_settings_terminal` manages.",
		api:     "SYNO.Backup.Service.NetworkBackup",
		version: 1,
		// DSM reads a write without enable as enable = false, and its own
		// page sends the two switches together.
		carry: []string{"enable", "enable_rsync_account"},
		fields: []field{
			{"enabled", "Enable rsync service.", flagOf("enable")},
			{
				"accounts_enabled",
				"Enable rsync accounts: rsync clients sign in with passwords for rsync only, not with DSM's.",
				flagOf("enable_rsync_account"),
			},
		},
	},
	{
		name:  "ftp_security",
		where: "Control Panel > File Services > FTP > Advanced Settings",
		about: "Who may use FTP and where they are kept. Anonymous FTP lets anyone who can reach the FTP " +
			"service in without a password: keep it off on a NAS reachable from the internet. Which users are " +
			"kept to which folder is not managed here.",
		api:     "SYNO.Core.FileServ.FTP.Security",
		version: 1,
		fields: []field{
			{
				"chroot_users",
				"Change user root directories: keep FTP users in the folders DSM's rules give them.",
				flagOf("user_chroot"),
			},
			{"anonymous_enabled", "Enable anonymous FTP.", flagOf("anonymous")},
			{
				"anonymous_chroot",
				"Keep anonymous users in anonymous_chroot_share.",
				flagOf("anonymous_chroot"),
			},
			{
				"anonymous_chroot_share",
				"The shared folder anonymous users are kept in, by name. It must be one DSM offers for " +
					"anonymous FTP, as its own page lists them (error 1905 otherwise); a new shared folder is not.",
				textOf("anonymous_chroot_share"),
			},
			{
				"apply_default_umask",
				"Apply the default UNIX permission mask to files uploaded over FTP.",
				flagOf("enable_umask"),
			},
		},
	},
	{
		name:  "tftp",
		where: "Control Panel > File Services > Advanced > TFTP",
		about: "**TFTP has no sign-in:** every client in the allowed range can read the root folder, and with " +
			"`read_write` change and overwrite what is in it. DSM's default range, `0.0.0.0` to " +
			"`255.255.255.255`, allows every client: set a narrow range before turning TFTP on, choose a root " +
			"folder that holds only what TFTP clients need, and keep TFTP (UDP port 69) unreachable from the " +
			"internet. DSM keeps the root folder once it has one, also when TFTP is turned off.",
		api:     "SYNO.Core.TFTP",
		version: 1,
		fields: []field{
			{
				"enabled",
				"Enable TFTP service. DSM needs root_folder to turn it on (error 6006).",
				flagOf("enable"),
			},
			{
				"root_folder",
				"The folder TFTP clients see, as a path on the NAS such as `/media/tftp`; it must exist (error " +
					"6013 otherwise). DSM reports an empty path while it has none, and keeps one once set.",
				sharePathCodec{at("root_path")},
			},
			{
				"permission",
				"What TFTP clients may do: read files only, or also write them.",
				enumCodec{at("permission"), []choice{{"read_only", "r"}, {"read_write", "rw"}}},
			},
			{
				"allowed_clients_start",
				"The first IPv4 address of the clients allowed to connect.",
				ipv4Codec("startip"),
			},
			{
				"allowed_clients_end",
				"The last IPv4 address of the clients allowed to connect.",
				ipv4Codec("endip"),
			},
			{"log_enabled", "Enable TFTP transfer logs.", flagOf("enable_log")},
			{
				"timeout",
				"Seconds without an answer before a packet is sent again, 1 to 255.",
				intCodec{at: at("timeout"), lo: ptr(1), hi: ptr(255)},
			},
		},
	},
	{
		name:  "transfer_log",
		where: "Control Panel > File Services",
		about: "Each file service's option to log file transfers, which Log Center shows. Which SMB " +
			"operations are logged is not managed here. DSM's TFTP page sets `tftp` together with " +
			"`synology_settings_tftp`'s `log_enabled`; they are separate settings in DSM.",
		api:     "SYNO.Core.SyslogClient.FileTransfer",
		version: 1,
		fields: []field{
			{"smb", "Log SMB transfers.", flagOf("cifs")},
			{"afp", "Log AFP transfers.", flagOf("afp")},
			{"ftp", "Log FTP transfers.", flagOf("ftp")},
			{"tftp", "Log TFTP transfers.", flagOf("tftp")},
			{"file_station", "Log File Station transfers.", flagOf("filestation")},
			{"webdav", "Log WebDAV transfers.", flagOf("webdav")},
		},
	},
	{
		name:    "reflink_copy",
		where:   "Control Panel > File Services > Advanced",
		about:   "Reflink copy: on a Btrfs volume, a copy shares the original's data blocks until either changes.",
		api:     "SYNO.Core.FileServ.ReflinkCopy",
		version: 1,
		fields: []field{
			{"enabled", "Enable reflink copy.", flagOf("reflink_copy_enable")},
		},
	},

	// --- User & Group --------------------------------------------------------
	{
		name:  "password_policy",
		where: "Control Panel > User & Group > Advanced > Password Settings",
		api:   "SYNO.Core.User.PasswordPolicy", version: 1,
		// DSM takes the strength rules whole or not at all (error 4203).
		prepare: completePasswordRules,
		fields: []field{
			{
				"reset_by_email",
				"Let users reset a forgotten password by email.",
				flagOf("enable_reset_passwd_by_email"),
			},
			{
				"change_at_first_login",
				"Require new users to change their password at first login.",
				flagOf("password_must_change"),
			},
			{
				"exclude_username",
				"A password must not contain the user name.",
				boolCodec{at: at("strong_password", "exclude_username")},
			},
			{
				"mixed_case",
				"A password must mix upper and lower case.",
				boolCodec{at: at("strong_password", "mixed_case")},
			},
			{
				"numeric",
				"A password must contain a digit.",
				boolCodec{at: at("strong_password", "included_numeric_char")},
			},
			{
				"special_characters",
				"A password must contain a special character.",
				boolCodec{at: at("strong_password", "included_special_char")},
			},
			{
				"min_length_enabled",
				"Require a minimum length.",
				boolCodec{at: at("strong_password", "min_length_enable")},
			},
			{
				"min_length",
				"The minimum length.",
				intCodec{at: at("strong_password", "min_length"), lo: ptr(8), hi: ptr(127)},
			},
			{
				"history",
				"How many previous passwords a new one must differ from; 0 for none.",
				intCodec{at: at("strong_password", "history_num"), lo: ptr(0)},
			},
			{
				"exclude_common_passwords",
				"A password must not be a commonly used one.",
				boolCodec{at: at("strong_password", "exclude_common_password")},
			},
		},
	},
	{
		name:  "password_expiry",
		where: "Control Panel > User & Group > Advanced > Password Expiration",
		api:   "SYNO.Core.User.PasswordExpiry", version: 1,
		fields: []field{
			{"enabled", "Enable password expiration.", flagOf("password_expire_enable")},
		},
	},
	{
		name:  "user_home",
		where: "Control Panel > User & Group > Advanced > User Home",
		api:   "SYNO.Core.User.Home", version: 1,
		fields: []field{
			{"enabled", "Enable user home service.", flagOf("enable")},
			{"recycle_bin", "Enable the Recycle Bin of user homes.", flagOf("enable_recycle_bin")},
		},
	},

	// --- External Access -----------------------------------------------------
	{
		name:    "external_access",
		where:   "Control Panel > External Access > Advanced",
		about:   "The address and ports DSM gives out for access from outside, in links and notifications.",
		api:     "SYNO.Core.Web.DSM.External",
		version: 1,
		fields: []field{
			{"hostname", "Hostname or static IP.", textOf("hostname")},
			{"http_port", "External HTTP port.", portCodec("http_port")},
			{"https_port", "External HTTPS port.", portCodec("https_port")},
		},
	},
	{
		name:  "quickconnect_upnp",
		where: "Control Panel > External Access > QuickConnect",
		about: "QuickConnect's option to set up port forwarding on the router by UPnP.",
		api:   "SYNO.Core.QuickConnect.Upnp", version: 1,
		fields: []field{
			{"enabled", "Let QuickConnect configure the router by UPnP.", flagOf("enabled")},
		},
	},

	// --- Network -------------------------------------------------------------
	{
		name:  "network",
		where: "Control Panel > Network > General",
		api:   "SYNO.Core.Network", version: 2,
		fields: []field{
			{"server_name", "Server name.", textOf("server_name")},
			{"manual_dns", "Manually configure DNS server.", flagOf("dns_manual")},
			{"dns_primary", "Preferred DNS server.", textOf("dns_primary")},
			{"dns_secondary", "Alternative DNS server.", textOf("dns_secondary")},
			{
				"use_dhcp_domain",
				"Apply the domain name provided by DHCP server.",
				flagOf("use_dhcp_domain"),
			},
			{
				"prefer_ipv4",
				"First use IPv4 address to resolve domain names.",
				flagOf("ipv4_first"),
			},
			{"multiple_gateways", "Enable Multiple Gateways.", flagOf("multi_gateway")},
			{
				"ip_conflict_detection",
				"Enable IP conflict detection.",
				flagOf("enable_ip_conflict_detect"),
			},
			{
				"arp_ignore",
				"Reply to ARP requests only if the target IP address is a local address configured on the incoming interface.",
				flagOf("arp_ignore"),
			},
		},
	},
	{
		name:    "proxy",
		where:   "Control Panel > Network > General > Proxy",
		about:   "The proxy server DSM itself uses. Proxy authentication is not managed: it holds a password.",
		api:     "SYNO.Core.Network.Proxy",
		version: 1,
		fields: []field{
			{"enabled", "Connect via a proxy server.", flagOf("enable")},
			{"http_host", "Address of the HTTP proxy.", textOf("http_host")},
			{
				"http_port",
				"Port of the HTTP proxy.",
				intCodec{at: at("http_port"), asString: true, lo: ptr(1), hi: ptr(65535)},
			},
			{"https_host", "Address of the HTTPS proxy.", textOf("https_host")},
			{
				"https_port",
				"Port of the HTTPS proxy.",
				intCodec{at: at("https_port"), asString: true, lo: ptr(1), hi: ptr(65535)},
			},
			{"bypass_local", "Bypass proxy server for local addresses.", flagOf("enable_bypass")},
		},
	},

	// --- Security ------------------------------------------------------------
	{
		name:  "security",
		where: "Control Panel > Security > Security",
		api:   "SYNO.Core.Security.DSM", version: 6,
		fields: []field{
			{
				"logout_timer",
				"Logout timer, in minutes.",
				intCodec{at: at("timeout"), lo: ptr(1), hi: ptr(65535)},
			},
			{
				"skip_ip_checking",
				"Enhance browser compatibility by skipping IP checking.",
				flagOf("skip_ip_checking"),
			},
			{
				"csrf_protection",
				"Improve protection against cross-site request forgery attacks.",
				flagOf("enable_csrf_protection"),
			},
			{
				"csp_header",
				"Improve security with HTTP Content Security Policy (CSP) header.",
				flagOf("csp_header_option"),
			},
			{
				"clear_sessions_on_restart",
				"Clear all saved user login sessions upon system restart.",
				flagOf("restart_clean_session"),
			},
			{
				"allow_stay_signed_in",
				"Allow users to stay signed in on web browsers.",
				flagOf("allow_stay_signed_in_option"),
			},
			{
				"allow_trusted_devices",
				"Allow users on web browsers to skip 2-factor authentication by trusting devices.",
				flagOf("allow_trust_device_2fa_option"),
			},
			{
				"allow_emergency_codes",
				"Enable users to sign in using an emergency verification code sent by email for 2-factor authentication.",
				flagOf("allow_2fa_device_lost_option"),
			},
		},
	},
	{
		name:  "embedding",
		where: "Control Panel > Security > Security",
		about: "Whether other web sites may show DSM in an iFrame.",
		api:   "SYNO.Core.Security.DSM.Embed", version: 1,
		fields: []field{
			{"blocked", "Do not allow DSM to be embedded with iFrame.", flagOf("enable_block")},
			{
				"allowed_sites",
				"Sites that may embed DSM all the same.",
				stringListCodec{at("whitelist")},
			},
		},
	},
	{
		name:    "firewall",
		where:   "Control Panel > Security > Firewall",
		about:   "The firewall's switch and the profile it uses. The profile's rules are not managed here.",
		api:     "SYNO.Core.Security.Firewall",
		version: 1,
		fields: []field{
			{"enabled", "Enable firewall.", flagOf("enable_firewall")},
			{"profile", "Firewall profile.", textOf("profile_name")},
		},
	},
	{
		name:  "firewall_notifications",
		where: "Control Panel > Security > Firewall",
		api:   "SYNO.Core.Security.Firewall.Conf", version: 1,
		fields: []field{
			{"enabled", "Enable firewall notifications.", flagOf("enable_port_check")},
		},
	},
	{
		name:  "auto_block",
		where: "Control Panel > Security > Protection > Auto Block",
		about: "Its allow and block lists are not managed here.",
		api:   "SYNO.Core.Security.AutoBlock", version: 1,
		// DSM refuses a write without them (error 5100), and enable_expire
		// says whether unblock_after_days applies.
		carry:   []string{"enable", "attempts", "within_mins"},
		prepare: autoBlockExpiry,
		fields: []field{
			{
				"enabled",
				"Enable auto block. While it is off, DSM keeps no other setting.",
				flagOf("enable"),
			},
			{
				"attempts",
				"Login attempts before an address is blocked, 1 to 99999.",
				intCodec{at: at("attempts"), lo: ptr(1), hi: ptr(99999)},
			},
			{
				"within_minutes",
				"Within (minutes), 1 to 99999.",
				intCodec{at: at("within_mins"), lo: ptr(1), hi: ptr(99999)},
			},
			{
				"unblock_after_days",
				"Unblock after (days), up to 999; 0 keeps blocks for ever.",
				intCodec{at: at("expire_day"), lo: ptr(0), hi: ptr(999)},
			},
		},
	},
	{
		name:  "account_protection",
		where: "Control Panel > Security > Account > Account Protection",
		api:   "SYNO.Core.SmartBlock", version: 1,
		fields: []field{
			{"enabled", "Enable Account Protection.", flagOf("enabled")},
			{
				"untrusted_attempts",
				"Login attempts from an untrusted client.",
				atLeast("untrust_try", 1),
			},
			{
				"untrusted_within_minutes",
				"Within (minutes), for an untrusted client.",
				atLeast("untrust_minute", 1),
			},
			{
				"untrusted_unblock_minutes",
				"Cancel account protection for an untrusted client (minutes later).",
				atLeast("untrust_lock", 1),
			},
			{"trusted_attempts", "Login attempts from a trusted client.", atLeast("trust_try", 1)},
			{
				"trusted_within_minutes",
				"Within (minutes), for a trusted client.",
				atLeast("trust_minute", 1),
			},
			{
				"trusted_unblock_minutes",
				"Unblock a trusted client (minutes later).",
				atLeast("trust_lock", 1),
			},
		},
	},
	{
		name:    "two_factor",
		where:   "Control Panel > Security > Account > 2-Factor Authentication",
		about:   "Which users must sign in with 2-factor authentication. The users and groups of `custom` are not managed here.",
		api:     "SYNO.Core.OTP.EnforcePolicy",
		version: 1,
		fields: []field{
			{
				"enforced_for",
				"Enforce 2-factor authentication for: nobody, administrator group users, all users, or specific users or groups.",
				enumCodec{
					at("otp_enforce_option"),
					[]choice{
						{
							"none",
							"none",
						},
						{"administrators", "admin"},
						{"all_users", "user"},
						{"custom", "custom"},
					},
				},
			},
		},
	},
	{
		name:  "tls",
		where: "Control Panel > Security > Advanced > TLS / SSL Profile Level",
		about: "The default level. A service set to its own level keeps it.",
		api:   "SYNO.Core.Web.Security.TLSProfile", version: 1,
		fields: []field{
			{
				"level",
				"Modern, intermediate or old backward compatibility.",
				enumCodec{at("default-level"), []choice{
					{"modern", 1}, {"intermediate", 2}, {"old", 3},
				}},
			},
		},
	},
	{
		name:  "http_compression",
		where: "Control Panel > Security > Advanced",
		api:   "SYNO.Core.Web.Security.HTTPCompression", version: 1,
		fields: []field{
			{"enabled", "Enable HTTP Compression.", flagOf("http_compression")},
		},
	},

	// --- Terminal & SNMP -----------------------------------------------------
	{
		name:  "terminal",
		where: "Control Panel > Terminal & SNMP > Terminal",
		api:   "SYNO.Core.Terminal", version: 3,
		fields: []field{
			{"ssh_enabled", "Enable SSH service.", flagOf("enable_ssh")},
			{"ssh_port", "Port of the SSH service.", portCodec("ssh_port")},
			{"telnet_enabled", "Enable Telnet service.", flagOf("enable_telnet")},
			{
				"console_port_disabled",
				"Prohibit the use of console port.",
				flagOf("forbid_console"),
			},
			{
				"ssh_ciphers",
				"The SSH ciphers in use, such as `aes256-gcm@openssh.com`. Each must be one DSM supports; at least " +
					"one is needed.",
				algorithmsCodec{at("ssh_cipher")},
			},
			{
				"ssh_kex_algorithms",
				"The SSH key exchange algorithms in use, such as `curve25519-sha256`.",
				algorithmsCodec{at("ssh_kex")},
			},
			{
				"ssh_macs",
				"The SSH message authentication codes in use, such as `hmac-sha2-256-etm@openssh.com`.",
				algorithmsCodec{at("ssh_mac")},
			},
		},
	},
	{
		name:  "snmp",
		where: "Control Panel > Terminal & SNMP > SNMP",
		secrets: []secret{
			{
				name:  "community",
				about: "The community of SNMPv1 and SNMPv2c.",
				key:   "rocommunity",
				validators: []validator.String{
					stringvalidator.LengthBetween(1, 64), snmpCharacters,
				},
				needs: []need{{"enabled", "enable_snmp"}, {"v1_v2c", "enable_snmp_v1v2"}},
			},
			{
				name:       "v3_auth_password",
				about:      "The SNMPv3 user's authentication password, 8 to 127 characters.",
				key:        "password",
				validators: snmpPassword,
				needs:      []need{{"enabled", "enable_snmp"}, {"v3", "enable_snmp_v3"}},
			},
			{
				name:       "v3_privacy_password",
				about:      "The SNMPv3 privacy password, 8 to 127 characters.",
				key:        "privacy_key",
				validators: snmpPassword,
				needs: []need{
					{"enabled", "enable_snmp"},
					{"v3", "enable_snmp_v3"},
					{"v3_privacy_enabled", "enable_privacy"},
				},
			},
		},
		api: "SYNO.Core.SNMP", version: 1,
		// DSM checks the switches together (error 2202).
		carry: []string{"enable_snmp", "enable_snmp_v1v2", "enable_snmp_v3"},
		fields: []field{
			{"enabled", "Enable SNMP service.", flagOf("enable_snmp")},
			{"v1_v2c", "SNMPv1, SNMPv2c service.", flagOf("enable_snmp_v1v2")},
			{"v3", "SNMPv3 service.", flagOf("enable_snmp_v3")},
			{"device_name", "Device name.", textOf("name")},
			{"location", "Device location.", textOf("location")},
			{"contact", "Contact.", textOf("contact")},
			{"v3_username", "The SNMPv3 user's name.", textOf("rouser")},
			{
				"v3_auth_protocol",
				"The SNMPv3 authentication protocol: `MD5` or `SHA`.",
				enumCodec{at("auth_type"), []choice{{"MD5", "MD5"}, {"SHA", "SHA"}}},
			},
			{"v3_privacy_enabled", "Encrypt SNMPv3 traffic.", flagOf("enable_privacy")},
			{
				"v3_privacy_protocol",
				"The SNMPv3 privacy protocol: `DES` or `AES`.",
				enumCodec{at("privacy_type"), []choice{{"DES", "DES"}, {"AES", "AES"}}},
			},
		},
	},

	// --- Regional Options ----------------------------------------------------
	{
		name:  "time",
		where: "Control Panel > Regional Options > Time",
		api:   "SYNO.Core.Region.NTP", version: 3,
		// DSM refuses a write without them (error 5701).
		carry: []string{"enable_ntp", "server", "timezone", "date_format", "time_format"},
		fields: []field{
			{
				"source",
				"Synchronize with an NTP server, or set the time manually.",
				enumCodec{at("enable_ntp"), []choice{
					{"ntp", "ntp"}, {"manual", "manual"},
				}},
			},
			{"ntp_server", "NTP server.", textOf("server")},
			{"timezone", "Time zone, by DSM's name for it.", textOf("timezone")},
			{
				"date_format",
				"Date format, as DSM writes it, such as `m/d/Y` or `Y-m-d`.",
				textOf("date_format"),
			},
			{
				"time_format",
				"Time format, as DSM writes it: `H:i` for 24 hours, `h:i A` for 12.",
				textOf("time_format"),
			},
		},
	},
	{
		name:  "language",
		where: "Control Panel > Regional Options > Language",
		api:   "SYNO.Core.Region.Language", version: 1,
		// DSM's own page sends the three together.
		carry: []string{"language", "maillang", "codepage"},
		fields: []field{
			{
				"display_language",
				"Display language, by DSM's code; `def` follows the browser.",
				textOf("language"),
			},
			{
				"codepage",
				"Code page for file names from older clients, by DSM's code such as `enu`.",
				textOf("codepage"),
			},
			{
				"notification_language",
				"The language of DSM's notifications, by DSM's code such as `enu`.",
				textOf("maillang"),
			},
		},
	},
	{
		name:  "ntp_server",
		where: "Control Panel > Regional Options > NTP Service",
		about: "DSM as a time server for other devices on the network.",
		api:   "SYNO.Core.Region.NTP.Server", version: 1,
		fields: []field{
			{
				"enabled",
				"Enable NTP service: other devices may set their clocks from DSM, over UDP port 123.",
				flagOf("enable"),
			},
		},
	},

	// --- Hardware & Power ----------------------------------------------------
	{
		name:  "power_recovery",
		where: "Control Panel > Hardware & Power > General > Power Recovery",
		api:   "SYNO.Core.Hardware.PowerRecovery", version: 1,
		fields: []field{
			{
				"restart_after_power_failure",
				"Restart automatically when power supply issue is fixed.",
				flagOf("rc_power_config"),
			},
		},
	},
	{
		name:  "memory_compression",
		where: "Control Panel > Hardware & Power > General > Memory Compression",
		api:   "SYNO.Core.Hardware.ZRAM", version: 1,
		fields: []field{
			{
				"enabled",
				"Enable Memory Compression to improve system responsiveness.",
				flagOf("enable_zram"),
			},
		},
	},
	{
		name:  "beep",
		where: "Control Panel > Hardware & Power > General > Beep Control",
		about: "When the NAS beeps.",
		api:   "SYNO.Core.Hardware.BeepControl", version: 1,
		fields: []field{
			{"fan_failure", "Cooling fan malfunctions.", flagOf("fan_fail")},
			{
				"volume_or_cache_failure",
				"Volume or SSD cache is abnormal.",
				flagOf("volume_or_cache_crash"),
			},
			{"power_on", "System powers on.", flagOf("poweron_beep")},
			{
				"power_off",
				"System shuts down after pressing power button.",
				flagOf("poweroff_beep"),
			},
		},
	},
	{
		name:  "fan",
		where: "Control Panel > Hardware & Power > General > Fan Speed Mode",
		about: "Which modes there are depends on the model.",
		api:   "SYNO.Core.Hardware.FanSpeed", version: 1,
		fields: []field{
			{"mode", "Fan speed mode.", enumCodec{at("dual_fan_speed"), []choice{
				{"quiet", "quietfan"},
				{"cool", "coolfan"},
				{"full", "fullfan"},
				{"low_power", "quietstopfan"},
				{"high", "highfan"},
				{"low", "lowfan"},
			}}},
		},
	},
	{
		name:  "led",
		where: "Control Panel > Hardware & Power > LED Brightness",
		api:   "SYNO.Core.Hardware.Led.Brightness", version: 1,
		fields: []field{
			{
				"brightness",
				"Brightness, from 0 to 7. The brightness schedule is not managed here.",
				intCodec{at: at("led_brightness"), lo: ptr(0), hi: ptr(7)},
			},
		},
	},
	{
		name:  "hibernation",
		where: "Control Panel > Hardware & Power > HDD Hibernation",
		api:   "SYNO.Core.Hardware.Hibernation", version: 1,
		fields: []field{
			{
				"internal_disk_idle_minutes",
				"Minutes of inactivity before internal drives hibernate; 0 never.",
				atLeast("internal_hd_idletime", 0),
			},
			{
				"advanced_hibernation",
				"Enable advanced drive hibernation to minimize power consumption.",
				boolCodec{at: at("sata_deep_sleep"), style: boolNumber},
			},
			{
				"usb_disk_idle_minutes",
				"Minutes of inactivity before external drives hibernate; 0 never.",
				atLeast("usb_idletime", 0),
			},
			{"auto_poweroff", "Enable auto poweroff.", flagOf("auto_poweroff_enable")},
			{"log", "Enable hibernation logs.", flagOf("enable_log")},
			{
				"ignore_windows_broadcasts",
				"Ignore broadcasting packets from Windows Explorer.",
				flagOf("ignore_netbios_broadcast"),
			},
		},
	},
	{
		name:  "ups",
		where: "Control Panel > Hardware & Power > UPS",
		about: "SNMP UPS settings are not managed here.",
		api:   "SYNO.Core.ExternalDevice.UPS", version: 1,
		fields: []field{
			{"enabled", "Enable UPS support.", flagOf("enable")},
			{
				"mode",
				"UPS type: a USB UPS, an SNMP UPS, or a UPS server on another Synology NAS.",
				enumCodec{at("mode"), []choice{
					{"usb", "USB"}, {"snmp", "SNMP"}, {"synology_server", "SLAVE"},
				}},
			},
			{
				"standby_delay",
				"Seconds on battery before the NAS enters Standby Mode, in which services stop and volumes are unmounted: from 0 to 259200 (72 hours), or -1 to wait until the battery is low.",
				intCodec{at: at("delay_time"), lo: ptr(-1), hi: ptr(259200)},
			},
			{
				"shutdown_ups",
				"Shut down UPS when the system enters Standby Mode.",
				flagOf("shutdown_device"),
			},
			{"network_server", "Enable network UPS server.", flagOf("ACL_enable")},
			{
				"network_server_clients",
				"IP addresses of the devices allowed to use the network UPS server.",
				stringListCodec{at("ACL_list")},
			},
		},
	},

	// --- External Devices ----------------------------------------------------
	{
		name:  "usb",
		where: "Control Panel > External Devices > Settings",
		api:   "SYNO.Core.ExternalDevice.Storage.Setting", version: 1,
		fields: []field{
			{"usb_ports_disabled", "Prohibit the use of USB port.", flagOf("forbid_usb")},
			{
				"non_admin_eject",
				"Allow non-admin users to eject USB devices.",
				flagOf("non_admin_eject"),
			},
			{"delayed_allocation", "Enable delayed allocation for ext4.", flagOf("delalloc")},
		},
	},

	// --- Update & Restore ----------------------------------------------------
	{
		name:  "dsm_update",
		where: "Control Panel > Update & Restore > DSM Update > Update Settings",
		api:   "SYNO.Core.Upgrade.Setting", version: 4,
		fields: []field{
			{
				"auto_update",
				"Automatically install important updates, automatically install the latest updates, or notify and let you decide.",
				enumCodec{at("autoupdate_type"), []choice{
					{"important", "hotfix-security"}, {"latest", "hotfix"}, {"notify", "notify"},
				}},
			},
			{
				"schedule_week_days",
				"Days of the week updates are installed, as DSM writes them: digits from 0 (Sunday) to 6, comma-separated.",
				stringCodec{at: at("schedule", "week_day")},
			},
			{
				"schedule_hour",
				"Hour of the update window.",
				intCodec{at: at("schedule", "hour"), lo: ptr(0), hi: ptr(23)},
			},
			{
				"schedule_minute",
				"Minute of the update window.",
				intCodec{at: at("schedule", "minute"), lo: ptr(0), hi: ptr(59)},
			},
		},
	},

	// --- Applications --------------------------------------------------------
	{
		name:  "package_center",
		where: "Package Center > Settings",
		api:   "SYNO.Core.Package.Setting", version: 1,
		fields: []field{
			{
				"auto_update",
				"Package auto-update: off, all packages to important versions, all packages to the latest versions, or a policy per package.",
				packageAutoUpdate,
			},
			{"email_notification", "Enable email notification.", flagOf("enable_email")},
			{"desktop_notification", "Enable desktop notification.", flagOf("enable_dsm")},
		},
	},
	{
		name:  "security_advisor",
		where: "Security Advisor > Advanced",
		about: "The schedule of the security scan.",
		api:   "SYNO.Core.SecurityScan.Conf", version: 1,
		// A write takes its keys in one Input object, and the schedule's
		// keys, with the Task Scheduler task DSM keeps for it, together.
		wrap:  "Input",
		carry: []string{"enableSchedule", "weekday", "hour", "minute", "scheduleTaskId"},
		// Writing the checklist resets a custom one's real-time checks, even
		// when it stays the same.
		onlyChanged: []string{"checklist"},
		also: &alsoWrite{
			field: "checklist", api: "SYNO.SecurityAdvisor.Conf", version: 1, param: "group",
		},
		fields: []field{
			{"scheduled", "Run the scan on a schedule.", flagOf("enableSchedule")},
			{
				"hour",
				"The hour the scan runs, 0 to 23.",
				intCodec{at: at("hour"), lo: ptr(0), hi: ptr(23)},
			},
			{
				"minute",
				"The minute the scan runs, 0 to 59.",
				intCodec{at: at("minute"), lo: ptr(0), hi: ptr(59)},
			},
			{
				"week_days",
				"Days of the week the scan runs, as DSM writes them: digits from 0 (Sunday) to 6, comma-separated.",
				textOf("weekday"),
			},
			{
				"checklist",
				"The checklist the scan uses: `home`, `company` or `custom`. Changing it may reset which " +
					"real-time checks a custom checklist has on. DSM's page chooses the items of `custom`.",
				renamedCodec{stringCodec{at: at("defaultGroup")}, "argGroup"},
			},
		},
	},
	{
		name:    "security_advisor_reports",
		where:   "Security Advisor > Advanced > Report Settings",
		about:   "The reports Security Advisor makes of its scans. The scan's schedule is `synology_settings_security_advisor`.",
		api:     "SYNO.SecurityAdvisor.Conf",
		version: 1,
		// As DSM's page does: only what changed.
		onlyChanged: []string{"daily_report", "monthly_report", "location"},
		check:       checkReports,
		fields: []field{
			{"daily_report", "Make a daily report.", flagOf("enable_daily_report")},
			{"monthly_report", "Make a monthly report.", flagOf("enable_monthly_report")},
			{
				"location",
				"The folder the reports are saved in: a shared folder and a path in it, without a slash in " +
					"front, such as `reports/security`. Empty when none is chosen; a report needs one.",
				textOf("location"),
			},
		},
	},
	{
		name:  "resource_monitor",
		where: "Resource Monitor > Settings",
		api:   "SYNO.ResourceMonitor.Setting", version: 1,
		fields: []field{
			{
				"history_enabled",
				"Keep the history of resource usage, so that Resource Monitor can show past days.",
				flagOf("enable_history"),
			},
		},
	},
	{
		name:  "universal_search",
		where: "Universal Search > Settings",
		about: "It needs the Universal Search package: without it, DSM has no such API.",
		api:   "SYNO.Finder.Settings", version: 1,
		// A write takes the settings as one data object, and whole, as
		// DSM's own page sends them.
		wrap: "data",
		carry: []string{
			"enable_keyword_filter", "enable_preload_indices", "enable_cppjieba_dict",
			"enable_vmtouch", "vmtouch_reserve_mem", "display_vmtouch_option",
		},
		fields: []field{
			{
				"keyword_filter",
				"Leave common words out of searches.",
				flagOf("enable_keyword_filter"),
			},
			{
				"preload_indices",
				"Load the indexes into memory ahead of searches, for faster results.",
				flagOf("enable_preload_indices"),
			},
			{
				"chinese_dictionary",
				"Split Chinese text into words with a dictionary.",
				flagOf("enable_cppjieba_dict"),
			},
			{
				"keep_indexes_in_memory",
				"Lock the index files in memory (vmtouch).",
				flagOf("enable_vmtouch"),
			},
			{
				"reserved_memory",
				"The memory kept free while index files are locked in memory, as Universal Search counts it; 30 " +
					"by default.",
				atLeast("vmtouch_reserve_mem", 0),
			},
		},
	},

	// --- Indexing Service ----------------------------------------------------
	{
		name:  "media_indexing_schedule",
		where: "Control Panel > Indexing Service",
		about: "When DSM indexes photos, music and videos. A write sends the mode, and in `schedule` mode the " +
			"days, start hour and duration with it, as DSM takes the schedule whole.",
		api:     "SYNO.Core.MediaIndexing.Scheduler",
		version: 1,
		// DSM takes the mode alone for always, or the whole schedule.
		carry:   []string{"mode"},
		prepare: completeIndexingSchedule,
		fields: []field{
			{
				"mode",
				"Index whenever files change, or only within the schedule below.",
				enumCodec{at("mode"), []choice{{"always", "always"}, {"schedule", "schedule"}}},
			},
			{
				"days",
				"In `schedule` mode, the days indexing runs.",
				weekCodec{at("week")},
			},
			{
				"start_hour",
				"In `schedule` mode, the hour indexing starts, 0 to 23.",
				intCodec{at: at("start", "hour"), lo: ptr(0), hi: ptr(23)},
			},
			{
				"duration_hours",
				"In `schedule` mode, how many hours indexing runs, 1 to 24.",
				intCodec{at: at("duration"), lo: ptr(1), hi: ptr(24)},
			},
		},
	},
	{
		name:  "media_thumbnail_quality",
		where: "Control Panel > Indexing Service",
		about: "The quality of the thumbnails DSM makes of photos and videos.",
		api:   "SYNO.Core.MediaIndexing.ThumbnailQuality", version: 1,
		fields: []field{
			{
				"quality",
				"Thumbnail quality.",
				enumCodec{
					at("thumbnail_quality"),
					[]choice{{"normal", "normal"}, {"high", "high"}},
				},
			},
		},
	},

	// --- Info Center ---------------------------------------------------------
	{
		name:  "analytics",
		where: "Info Center > Device Analytics",
		api:   "SYNO.Core.DataCollect", version: 1,
		fields: []field{
			{"enabled", "Enable sending device analytics to Synology.", flagOf("enable")},
		},
	},

	// --- Support Center ------------------------------------------------------
	{
		name:  "remote_support",
		where: "Support Center > Support Services",
		about: "**Turning `enabled` on opens this NAS to Synology's support staff:** they can then reach DSM " +
			"remotely, from outside your network. The provider writes it only when configuration sets " +
			"`enabled`; left out, it is only read. Set `enabled = false` for a hardened NAS, and turn it on only " +
			"for the time of a support case. The diagnostic switches of the same page are not managed.",
		api:     "SYNO.Core.SupportForm.Service",
		version: 1,
		fields: []field{
			{
				"enabled",
				"Allow Synology Technical Support to access this NAS remotely. `true` opens the NAS to them.",
				flagOf("enable_support_channel"),
			},
		},
	},
	{
		name:  "fast_support",
		where: "Support Center > Support Services",
		about: "Lets Synology support collect system information from this NAS, which sends data about it to " +
			"Synology; it needs a Synology Account signed in to DSM. The provider writes it only when " +
			"configuration sets `enabled` to a value DSM does not have: DSM refuses a write of the value it " +
			"has (error 10002). DSM offers version 2 of the API, but its get fails there, so version 1 is used.",
		api:     "SYNO.SupportService.Setting",
		version: 1,
		fields: []field{
			{
				"enabled",
				"Allow Synology support to collect system information. `true` sends data about the NAS to " +
					"Synology.",
				flagOf("fast_support"),
			},
		},
	},

	// --- Login Portal --------------------------------------------------------
	{
		name:  "login_portal",
		where: "Control Panel > Login Portal > DSM",
		about: "DSM's own web server. The provider refuses to change `https_port` when it is the port the " +
			"provider connects to, which would cut it off in the middle of the apply: change that port in DSM, " +
			"then point the provider's `host` at the new port.",
		api:     "SYNO.Core.Web.DSM",
		version: 2,
		fields: []field{
			{"http_port", "DSM's HTTP port.", portCodec("http_port")},
			{"https_port", "DSM's HTTPS port.", portCodec("https_port")},
			{
				"https_redirect",
				"Automatically redirect HTTP connections to HTTPS.",
				flagOf("enable_https_redirect"),
			},
			{"hsts", "Enable HSTS: browsers keep to HTTPS.", flagOf("enable_hsts")},
			{"http2", "Enable HTTP/2.", flagOf("enable_spdy")},
			{"server_header_enabled", "Send a Server header.", flagOf("enable_server_header")},
			{"server_header", "Custom Server header.", textOf("server_header")},
			{
				"bonjour",
				"Enable Bonjour service discovery to locate the NAS.",
				flagOf("enable_avahi"),
			},
			{
				"ssdp",
				"Enable Windows network discovery to allow access via web browsers.",
				flagOf("enable_ssdp"),
			},
		},
	},
	{
		name:  "login_portal_applications",
		where: "Control Panel > Login Portal > Applications",
		about: "Options shared by every application's portal. An application's alias is " +
			"`synology_core_application_portal`.",
		api:     "SYNO.Core.AppPortal.Config",
		version: 1,
		fields: []field{
			{
				"show_title_bar",
				"Show DSM's title bar above an application opened through its portal; " +
					"the opposite of DSM's \"Remove banner\" option.",
				flagOf("show_titlebar"),
			},
		},
	},
	// --- Notification --------------------------------------------------------
	{
		name:  "notification_variables",
		where: "Control Panel > Notification > Advanced > Variables",
		about: "The values DSM puts into its notification messages. E-mail delivery is " +
			"`synology_core_notification_mail`.",
		api:     "SYNO.Core.Notification.Advance.Variables",
		version: 1,
		fields: []field{
			{
				"company_name",
				"The name messages give this NAS or its owner.",
				textOf("company_name"),
			},
			{
				"url",
				"The address messages link to, such as `https://nas.example.com:5001`; empty for none.",
				textOf("http_url"),
			},
		},
	},
}

// smbProtocols are the codes of DSM's SMB protocol lists.
var smbProtocols = []choice{{"SMB1", 0}, {"SMB2", 1}, {"SMB2_LARGE_MTU", 2}, {"SMB3", 3}}

// nfsMaxProtocol is DSM's "Maximum NFS protocol" list, which it keeps as two
// keys: whether NFSv4 is on, and its highest minor version.
var nfsMaxProtocol = combinedCodec{
	from:    []string{"enable_nfs_v4", "enabled_minor_ver"},
	choices: []string{"NFSv3", "NFSv4", "NFSv4.1"},
	read: func(dsm map[string]any) (string, bool, error) {
		if !anyKey(dsm, "enable_nfs_v4", "enabled_minor_ver") {
			return "", false, nil
		}
		v4, err := flag(dsm, "enable_nfs_v4")
		if err != nil {
			return "", false, err
		}
		if !v4 {
			return "NFSv3", true, nil
		}
		minor := int64(0)
		if raw, ok := dsm["enabled_minor_ver"]; ok && raw != nil {
			if minor, err = asInt(raw); err != nil {
				return "", false, err
			}
		}
		if minor >= 1 {
			return "NFSv4.1", true, nil
		}
		return "NFSv4", true, nil
	},
	write: func(choice string) map[string]any {
		minor := 0
		if choice == "NFSv4.1" {
			minor = 1
		}
		return map[string]any{"enable_nfs_v4": choice != "NFSv3", "enabled_minor_ver": minor}
	},
}

// packageAutoUpdate is Package Center's auto-update choice, which it keeps
// as three flags. This is how Package Center itself reads and writes them.
var packageAutoUpdate = combinedCodec{
	from:    []string{"enable_autoupdate", "autoupdateall", "autoupdateimportant"},
	choices: []string{"disabled", "important", "latest", "custom"},
	read: func(dsm map[string]any) (string, bool, error) {
		if !anyKey(dsm, "enable_autoupdate") {
			return "", false, nil
		}
		on, err := flag(dsm, "enable_autoupdate")
		if err != nil {
			return "", false, err
		}
		all, err := flag(dsm, "autoupdateall")
		if err != nil {
			return "", false, err
		}
		important, err := flag(dsm, "autoupdateimportant")
		if err != nil {
			return "", false, err
		}
		switch {
		case !on:
			return "disabled", true, nil
		case all:
			return "latest", true, nil
		case important:
			return "important", true, nil
		}
		return "custom", true, nil
	},
	write: func(choice string) map[string]any {
		return map[string]any{
			"enable_autoupdate":   choice != "disabled",
			"autoupdateall":       choice == "latest",
			"autoupdateimportant": choice == "important",
		}
	},
}

func ptr(n int64) *int64 { return &n }

// servicePort is the port of a service of the NAS: one DSM's web server does
// not use by default.
func servicePort(key string) intCodec {
	c := portCodec(key)
	c.noneOf = []int64{5000, 5001}
	return c
}

// ipv4Pattern matches an IPv4 address.
var ipv4Pattern = regexp.MustCompile(
	`^((25[0-5]|2[0-4][0-9]|1[0-9]{2}|[1-9]?[0-9])\.){3}(25[0-5]|2[0-4][0-9]|1[0-9]{2}|[1-9]?[0-9])$`,
)

func ipv4Codec(key string) stringCodec {
	return stringCodec{at: at(key), pattern: ipv4Pattern, example: "192.0.2.10"}
}

// nfsPacketSizes are the packet sizes DSM offers for NFS over UDP.
var nfsPacketSizes = []int64{4096, 8192, 16384, 32768}

// nfsAdvancedFlag sends custom_port_enable as a bool: DSM answers it as 0 or
// 1, but refuses it back as a number (error 2301).
func nfsAdvancedFlag(params, _ map[string]any) {
	v, ok := params["custom_port_enable"]
	if !ok {
		return
	}
	if _, isBool := v.(bool); isBool {
		return
	}
	if n, err := asInt(v); err == nil {
		params["custom_port_enable"] = n != 0
	}
}

// indexingScheduleKeys are the keys of the media indexing schedule besides
// its mode.
var indexingScheduleKeys = []string{"week", "start", "duration"}

// completeIndexingSchedule sends the schedule whole when a write is in
// schedule mode or sends any part of it: DSM takes the mode alone for
// always, or the mode with the days, start and duration.
func completeIndexingSchedule(params, current map[string]any) {
	partial := params["mode"] == "schedule"
	for _, k := range indexingScheduleKeys {
		if _, set := params[k]; set {
			partial = true
		}
	}
	if !partial {
		return
	}
	for _, k := range indexingScheduleKeys {
		if _, set := params[k]; set {
			continue
		}
		have, ok := current[k]
		if !ok {
			continue
		}
		if obj, isObj := have.(map[string]any); isObj {
			have = copyObject(obj)
		}
		params[k] = have
	}
}

// Resources returns a resource for every page.
func Resources() []func() resource.Resource {
	out := make([]func() resource.Resource, len(pages))
	for i, p := range pages {
		out[i] = newResource(p)
	}
	return out
}

// portRangePattern matches a range of ports as DSM writes it, low:high.
var portRangePattern = regexp.MustCompile(`^[0-9]{1,5}:[0-9]{1,5}$`)

// passwordRuleKeys are the keys of DSM's password strength rules, with the
// value each takes when DSM has none: DSM takes the rules whole, or as {}
// for none.
var passwordRuleKeys = map[string]any{
	"exclude_username":        false,
	"mixed_case":              false,
	"included_numeric_char":   false,
	"included_special_char":   false,
	"min_length_enable":       false,
	"min_length":              8,
	"history_num":             0,
	"exclude_common_password": false,
	"exclude_history":         false,
}

// completePasswordRules sends every strength rule when a write sends any.
func completePasswordRules(params, current map[string]any) {
	rules, ok := params["strong_password"].(map[string]any)
	if !ok {
		return
	}
	have, _ := current["strong_password"].(map[string]any)
	for k, def := range passwordRuleKeys {
		if _, set := rules[k]; set {
			continue
		}
		if v, ok := have[k]; ok {
			rules[k] = v
		} else {
			rules[k] = def
		}
	}
}

// autoBlockExpiry sends enable_expire, which DSM does not report: whether
// blocks expire, which is whether unblock_after_days is above 0.
func autoBlockExpiry(params, current map[string]any) {
	days, ok := params["expire_day"]
	if !ok {
		days = current["expire_day"]
	}
	n, _ := asInt(days)
	params["enable_expire"] = n > 0
	if n > 0 {
		params["expire_day"] = n
	}
}

// snmpCharacters are the characters DSM's page takes in SNMP's credentials.
var snmpCharacters = stringvalidator.RegexMatches(
	regexp.MustCompile("^[A-Za-z0-9~`!@#$%^&*()_\\-+=|/{\\[}\\];:<>,.?]*$"),
	"must be letters, digits and signs other than quotes, a backslash or a space",
)

// snmpPassword are the rules for both SNMPv3 passwords. DSM's page shows
// "dummypasswd" in place of a stored one, and takes it to mean no change.
var snmpPassword = []validator.String{
	stringvalidator.LengthBetween(8, 127), snmpCharacters, stringvalidator.NoneOf("dummypasswd"),
}

// checkReports refuses a report without a folder, and a folder with a slash in
// front, which DSM's page never sends.
func checkReports(config values) (string, error) {
	location, ok := config["location"].(types.String)
	if !ok || location.IsNull() || location.IsUnknown() {
		return "", nil
	}
	if strings.HasPrefix(location.ValueString(), "/") {
		return "location", errors.New(
			"location starts with a slash: write the shared folder first, such as reports/security")
	}
	if location.ValueString() != "" {
		return "", nil
	}
	for _, name := range []string{"daily_report", "monthly_report"} {
		if on, ok := config[name].(types.Bool); ok && on.ValueBool() {
			return "location", fmt.Errorf("%s is on, so location cannot be empty", name)
		}
	}
	return "", nil
}
