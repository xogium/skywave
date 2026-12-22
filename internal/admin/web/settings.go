// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

package web

import (
	"strings"

	"github.com/xogium/skywave/internal/config"
)

// level says where the configuration pages show a setting.
type level int

const (
	// basic settings are on the first page of their table.
	basic level = iota
	// advanced settings are on a page of their own.
	advanced
	// fileOnly settings are not on the pages: they guard the pages
	// themselves, or hold what a form cannot show.
	fileOnly
)

// setting is how the configuration pages present one key.
type setting struct {
	level level
	// group is the heading the setting is under.
	group string
	label string
	// hint says what the setting does, in full sentences.
	hint string
	// options are the values a setting that has only a few may take.
	options []string
}

// Headings of the groups of settings.
const (
	groupConnections = "Connections"
	groupListeners   = "Listeners"
	groupAccess      = "Who may listen"
	groupLimits      = "Limits"
	groupProxies     = "Proxies and other sites"
	groupFiles       = "Files and memory"
	groupLog         = "Log"
	groupStation     = "Station"
	groupNoSource    = "Without a source"
	groupRolls       = "Audio files around the stream"
	groupSource      = "Source"
	groupTiming      = "Timing of the source's audio"
	groupMetadata    = "Metadata"
	groupHLS         = "HLS"
	groupPublic      = "Public pages"
	groupWebhook     = "Webhook"
	groupCertificate = "Certificate"
)

// settings presents every configuration key, except that a key of a
// [[mount]] table that also exists in [mount_defaults] is listed only
// there. A test checks that none is missing.
var settings = map[string]setting{
	"server.listen":                      {basic, groupConnections, "Addresses for plain HTTP", "The addresses and ports to accept connections on without TLS, such as 0.0.0.0:8000. If you remove the address you are using now, you have to open the web admin at another one.", nil},
	"server.public_url":                  {basic, groupConnections, "Public URL", "The address listeners reach the server at, such as https://radio.example.com. Passkeys and security keys work only at this address.", nil},
	"server.max_listeners":               {basic, groupListeners, "Most listeners at once", "Counted across every mount.", nil},
	"server.max_listeners_per_address":   {advanced, groupLimits, "Most listeners from one address", "0 sets no such limit.", nil},
	"server.max_connections_per_address": {advanced, groupLimits, "Most connections from one address", "Counts connections of every kind. 0 sets no such limit.", nil},
	"server.max_mounts":                  {advanced, groupLimits, "Most mounts made by sources", "How many mounts that the configuration does not list may exist at once. With 0, sources can use only the listed mounts.", nil},
	"server.shutdown_timeout":            {advanced, groupLimits, "Time to finish when stopping", "How long open connections may take to finish when Skywave stops, such as 10s.", nil},
	"server.read_header_timeout":         {advanced, groupLimits, "Time to send a request's head", "How long a client may take, such as 10s.", nil},
	"server.request_body_timeout":        {advanced, groupLimits, "Longest pause in a request's body", "Applies to administration and metadata requests, such as 10s.", nil},
	"server.max_header_bytes":            {advanced, groupLimits, "Largest request head, in bytes", "A larger one is refused.", nil},
	"server.listener_write_timeout":      {advanced, groupLimits, "Time a listener may be stuck", "How long a listener may take to accept one write of audio before it is disconnected, such as 10s.", nil},
	"server.listener_send_buffer":        {advanced, groupLimits, "Send buffer of each listener, in bytes", "0 leaves it to the operating system.", nil},
	"server.proxy_protocol_from":         {advanced, groupProxies, "Proxies that send PROXY headers", "The IP addresses or ranges allowed to connect to an address that expects PROXY headers.", nil},
	"server.trusted_proxies":             {advanced, groupProxies, "Trusted reverse proxies", "The IP addresses or ranges of HTTP proxies whose X-Forwarded-For header is believed.", nil},
	"server.trusted_origins":             {advanced, groupProxies, "Other sites that may send requests", "Origins such as https://panel.example.com, whose pages may make a browser change something here.", nil},
	"server.metrics_from":                {advanced, groupProxies, "Addresses that may read the metrics", "The IP addresses or ranges that may read /metrics.", nil},
	"server.art_max_bytes":               {advanced, groupFiles, "Largest cover art image, in bytes", "", nil},
	"server.art_total_bytes":             {advanced, groupFiles, "All cover art together, in bytes", "", nil},
	"server.memory_limit":                {advanced, groupFiles, "Soft memory limit, in bytes", "0 keeps the limit Skywave started with, if any.", nil},
	"server.cache_dir":                   {advanced, groupFiles, "Directory for HLS rewind", "Where mounts that keep an HLS rewind on disk store it. While one does, another directory applies when Skywave next starts.", nil},
	// Pointing Skywave at another state directory would turn off every
	// second step, which a password alone must not be able to do.
	"server.state_dir": {level: fileOnly},
	// Letting relays and webhooks reach this machine and its network
	// would let a password alone reach services that only they can.
	"server.allow_private_destinations": {level: fileOnly},

	"log.level":  {advanced, groupLog, "Least severe message written", "", []string{"debug", "info", "warn", "error"}},
	"log.format": {advanced, groupLog, "Format", "text is readable lines, json one JSON object for each line.", []string{"text", "json"}},

	"admin.user":             {level: fileOnly},
	"admin.password_hash":    {level: fileOnly},
	"admin.require_two_step": {level: fileOnly},
	"admin.edit_config":      {level: fileOnly},

	"server.listener.address":         {basic, groupConnections, "Address", "The address and port, such as 0.0.0.0:8443.", nil},
	"server.listener.tls":             {basic, groupConnections, "Accept TLS, for HTTPS", "Needs at least one certificate in the configuration.", nil},
	"server.listener.http2":           {basic, groupConnections, "Offer HTTP/2", "Only on an address that accepts TLS.", nil},
	"server.listener.http3":           {basic, groupConnections, "Offer HTTP/3", "Only on an address that accepts TLS and does not expect PROXY headers. Also takes the same port on UDP.", nil},
	"server.listener.proxy_protocol":  {basic, groupConnections, "Expect PROXY headers", "For an address that only a proxy connects to. The proxy has to be in the server's list of proxies that send PROXY headers.", nil},
	"server.listener.shoutcast_mount": {basic, groupConnections, "Mount for Shoutcast sources", "When set, such as /live, this address takes Shoutcast sources instead of HTTP.", nil},

	"server.srt.address": {basic, groupConnections, "Address", "The UDP address and port, such as 0.0.0.0:9000.", nil},
	"server.srt.latency": {basic, groupConnections, "Latency", "How long packets are held so that lost ones can be sent again, from 20ms to 8s. On an address already in use, a new value applies when Skywave next starts.", nil},

	"tls.certificate.certificate_file": {basic, groupCertificate, "Certificate file", "A PEM file with the certificate, then any intermediate certificates. A relative name is relative to the configuration file's directory.", nil},
	"tls.certificate.key_file":         {basic, groupCertificate, "Private key file", "The PEM file with the certificate's private key.", nil},

	"event_webhook.url":    {basic, groupWebhook, "URL", "Receives a POST request with a JSON object for each event.", nil},
	"event_webhook.events": {basic, groupWebhook, "Events", "The names of the events to send, as docs/monitoring.md lists them, such as source_connected.", nil},
	// Headers can hold credentials, which a page should not show.
	"event_webhook.headers": {level: fileOnly},

	"mount.path":                 {basic, groupStation, "Path", "The path sources stream to and listeners play, such as /live.", nil},
	"mount.stream_name":          {basic, groupStation, "Name", "Left empty, the name the source sends is used.", nil},
	"mount.stream_description":   {basic, groupStation, "Description", "Left empty, the description the source sends is used.", nil},
	"mount.stream_genre":         {basic, groupStation, "Genre", "Left empty, the genre the source sends is used.", nil},
	"mount.stream_url":           {advanced, groupStation, "Website", "Left empty, the address the source sends is used.", nil},
	"mount.stream_public":        {advanced, groupStation, "Ask to be listed in directories", "Left at the default, what the source says is used.", []string{"yes", "no"}},
	"mount.stream_bitrate":       {advanced, groupStation, "Bitrate listeners are told, in kbit/s", "0 uses what the source says.", nil},
	"mount.fallback":             {basic, groupNoSource, "Fallback mount", "The path of a mount whose stream listeners hear while this one has no source, such as /autodj. It must be in the same format.", nil},
	"mount.fallback_file":        {basic, groupNoSource, "Fallback audio file", "A file played in a loop while there is neither a source nor a fallback mount playing. It must be in the same format. A relative name is relative to the configuration file's directory.", nil},
	"mount.fallback_file_title":  {advanced, groupNoSource, "Title of the fallback audio file", "What listeners see while the file plays.", nil},
	"mount.preroll_file":         {basic, groupRolls, "Audio file played to new listeners", "Listeners hear it when they connect, before the stream. It must be in the same format as the stream. HLS listeners do not hear it. A relative name is relative to the configuration file's directory.", nil},
	"mount.preroll_title":        {advanced, groupRolls, "Title of that file", "What listeners see while it plays. Left empty, the stream's own title is shown, unless the file holds one.", nil},
	"mount.preroll_repeat_after": {advanced, groupRolls, "Time away before a listener hears it again", "Such as 10m. 0s plays it on every connection.", nil},
	"mount.midroll_files":        {basic, groupRolls, "Audio files played in place of the stream", "One plays, for every listener, when you press Play a mid-roll now on the mount's page, or at the interval below, each in its turn. The stream goes on after it, without what was said or played meanwhile. The rules of the file for new listeners apply, except that HLS listeners hear these too.", nil},
	"mount.midroll_interval":     {advanced, groupRolls, "Time between two of those files", "Such as 30m. 0s plays none on its own.", nil},
	"mount.midroll_title":        {advanced, groupRolls, "Title of those files", "What listeners see while one plays. Left empty, the stream's own title is shown, unless the file holds one.", nil},
	"mount.postroll_file":        {basic, groupRolls, "Audio file played after the stream", "Listeners hear it when the stream ends with nothing to follow it, or when their time is up, before they are disconnected. The rules of the file for new listeners apply.", nil},
	"mount.postroll_title":       {advanced, groupRolls, "Title of that file", "What listeners see while it plays. Left empty, the stream's last title stays, unless the file holds one.", nil},
	"mount.shoutcast_id":         {advanced, groupSource, "Shoutcast stream ID", "The number Shoutcast sources give to stream to this mount. 0 gives it none.", nil},
	"mount.relay_url":            {advanced, groupSource, "Relay from", "The http or https URL of a stream on another server to play on this mount.", nil},
	"mount.relay_password_file":  {advanced, groupSource, "File with the relay's password", "", nil},
	"mount.srt_passphrase_file":  {advanced, groupSource, "File with the SRT passphrase", "SRT sources must encrypt their stream with it.", nil},

	"mount_defaults.source_user":           {basic, groupSource, "Source's user name", "", nil},
	"mount_defaults.source_password_hash":  {basic, groupSource, "New source password", "Only its hash is stored. A connected source stays connected.", nil},
	"mount_defaults.max_listeners":         {basic, groupListeners, "Most listeners of the mount at once", "0 sets no limit besides the server's.", nil},
	"mount_defaults.max_listener_duration": {advanced, groupListeners, "Longest time one listener may stay", "Such as 2h. The listener is then disconnected. 0s sets no limit.", nil},
	"mount_defaults.hls":                   {basic, groupListeners, "Serve HLS as well", "For players that prefer HLS, as on Apple devices.", nil},
	"mount_defaults.public_page":           {basic, groupPublic, "Show on the public pages", "Lists the mount at / while it is on air, and gives it a page with a player.", nil},
	"mount_defaults.public_songs":          {basic, groupPublic, "List the songs played on the public page", "", nil},
	"mount_defaults.source_timeout":        {advanced, groupSource, "Longest silence on the source's connection", "How long a source may send nothing at all before it is disconnected, such as 10s.", nil},
	"mount_defaults.on_source_conflict":    {advanced, groupSource, "When a second source connects", "reject refuses the new source, replace disconnects the current one.", []string{config.ConflictReject, config.ConflictReplace}},
	"mount_defaults.reconnect_grace":       {advanced, groupNoSource, "Time to wait for the source to return", "How long listeners stay connected without audio, such as 3s.", nil},
	"mount_defaults.silence_warning":       {advanced, groupTiming, "Warn after digital silence of", "Such as 30s. 0s turns the warning off.", nil},
	"mount_defaults.drift_warning_ppm":     {advanced, groupTiming, "Warn of clock drift over, in parts per million", "From 1 to 1000000, which is as good as never.", nil},
	"mount_defaults.unpaced_source":        {advanced, groupTiming, "When a source sends faster than real time", "throttle slows it down, refuse disconnects it.", []string{config.UnpacedThrottle, config.UnpacedRefuse}},
	"mount_defaults.unpaced_allowance":     {advanced, groupTiming, "How far ahead of real time a source may be", "Such as 10s.", nil},
	"mount_defaults.dejitter_buffer":       {advanced, groupTiming, "De-jitter buffer", "How much audio to hold back to smooth out uneven arrivals, up to 10s. 0s turns it off.", nil},
	"mount_defaults.buffer_size":           {advanced, groupListeners, "Audio kept in memory, in bytes", "Applies when the mount's stream next starts.", nil},
	"mount_defaults.burst_size":            {advanced, groupListeners, "Audio sent at once to a new listener, in bytes", "More lets players start sooner, but further behind.", nil},
	"mount_defaults.listener_allow_from":   {advanced, groupAccess, "Allow only these addresses", "IP addresses or ranges. Left empty, any address may listen.", nil},
	"mount_defaults.listener_deny_from":    {advanced, groupAccess, "Refuse these addresses", "IP addresses or ranges.", nil},
	"mount_defaults.listener_users_file":   {advanced, groupAccess, "File of listener accounts", "When set, listeners log in with one of its accounts.", nil},
	"mount_defaults.listener_url_key_file": {advanced, groupAccess, "File with the key for signed links", "When set, links made by skywave sign-url let listeners in.", nil},
	"mount_defaults.listener_webhook_url":  {advanced, groupAccess, "URL that decides who may listen", "Asked for each listener, as Icecast's URL authentication does.", nil},
	"mount_defaults.icy_metaint":           {advanced, groupMetadata, "Audio between two ICY titles, in bytes", "", nil},
	"mount_defaults.metadata_history":      {advanced, groupMetadata, "Metadata changes remembered", "From 0 to 100.", nil},
	"mount_defaults.song_log":              {advanced, groupMetadata, "How far back the song log goes", "Such as 6h. 0s turns it off.", nil},
	"mount_defaults.hls_segment":           {advanced, groupHLS, "Longest segment", "From 1s to 30s.", nil},
	"mount_defaults.hls_window":            {advanced, groupHLS, "Segments in the playlist", "From 3 to 60.", nil},
	"mount_defaults.hls_part":              {advanced, groupHLS, "Longest low-latency part", "From 200ms to the longest segment. 0s turns low-latency HLS off.", nil},
	"mount_defaults.hls_rewind":            {advanced, groupHLS, "How far back listeners can go", "From 1m to 3h. 0s turns the rewind off.", nil},
	"mount_defaults.hls_rewind_storage":    {advanced, groupHLS, "Where the rewind is kept", "", []string{config.StorageDisk, config.StorageMemory}},
}

// settingFor returns how the pages present k.
func settingFor(k config.Key) (setting, bool) {
	if s, ok := settings[k.Path]; ok {
		return s, true
	}
	s, ok := settings[k.Inherits]
	return s, ok && k.Inherits != ""
}

// configTable describes a table, or an array of tables, that has pages
// of its own.
type configTable struct {
	// name is the table's name, as in server or server.listener.
	name string
	// also names a table shown on the same pages.
	also string
	// title heads the table's page, and one names one table of an array
	// in a sentence, such as "mount".
	title, one string
	// label is the key whose value names a table of the array.
	label string
	// many heads the list of the array's tables.
	many string
	// change and of name a plain table in the links to its pages, after
	// "Change" and "Advanced settings of".
	change, of string
}

// configTables lists the tables that have pages, in the order the
// overview of the configuration shows them.
var configTables = []configTable{
	{name: "mount", title: "Mount", one: "mount", label: "path", many: "Mounts"},
	{name: "mount_defaults", title: "Settings of every mount", change: "the settings of every mount", of: "every mount"},
	{name: "server", also: "log", title: "Server", change: "the server's settings", of: "the server"},
	{name: "server.listener", title: "Address", one: "address", label: "address", many: "Addresses for HTTPS, PROXY headers or Shoutcast sources"},
	{name: "server.srt", title: "SRT address", one: "SRT address", label: "address", many: "Addresses for SRT sources"},
	{name: "tls.certificate", title: "Certificate", one: "certificate", label: "certificate_file", many: "TLS certificates"},
	{name: "event_webhook", title: "Event webhook", one: "event webhook", label: "url", many: "Event webhooks"},
}

// array reports whether t is an array of tables.
func (t configTable) array() bool { return t.many != "" }

// configTableNamed returns the table called name that has pages.
func configTableNamed(name string) (configTable, bool) {
	for _, t := range configTables {
		if t.name == name {
			return t, true
		}
	}
	return configTable{}, false
}

// tableOf splits k into the name of its table and its own name.
func tableOf(k config.Key) (table, name string) {
	i := strings.LastIndexByte(k.Path, '.')
	return k.Path[:i], k.Path[i+1:]
}

// shownKey is a key on a page, with how it is presented.
type shownKey struct {
	config.Key
	setting
	// table and name are the parts of the key's path.
	table, name string
}

// keysOn returns the keys of t at level l, in schema order.
func keysOn(t configTable, l level) []shownKey {
	var out []shownKey
	for _, k := range config.Keys() {
		table, name := tableOf(k)
		s, ok := settingFor(k)
		if ok && s.level == l && (table == t.name || table == t.also) {
			out = append(out, shownKey{Key: k, setting: s, table: table, name: name})
		}
	}
	return out
}
