// Switcher menu bar app: supervises the bundled switcher server and shows
// per-account usage in a custom-drawn dropdown (cards, toggles, logos).
// Single-file Swift, compiled with swiftc (no Xcode project).
import AppKit
import CryptoKit
import UserNotifications

let hubURL = URL(string: "http://127.0.0.1:8787")!

// The server can rotate this device token while the app is running.
func currentDeviceToken() -> String? {
    #if SWITCHER_LAYOUT_TEST
    return nil
    #else
    guard let raw = try? String(contentsOfFile: NSHomeDirectory() + "/.switcher/local-token", encoding: .utf8) else { return nil }
    let token = raw.trimmingCharacters(in: .whitespacesAndNewlines)
    return token.count == 64 ? token : nil
    #endif
}

// signRequest proves the app holds the device token without sending it: it
// signs the request's method, path, body, time and a one-time nonce with
// the token (X-Switcher-Proof; the server's internal/server/proof.go). A
// program that took Switcher's port, another account's say, learns nothing
// it could use. Sign last, once the URL and body are final.
func signRequest(_ request: inout URLRequest, token: String) {
    let seconds = String(Int(Date().timeIntervalSince1970))
    let nonce = UUID().uuidString.replacingOccurrences(of: "-", with: "").lowercased()
    request.setValue(nil, forHTTPHeaderField: "Authorization")
    request.setValue("v1.\(seconds).\(nonce).\(requestProof(request, token: token, seconds: seconds, nonce: nonce))",
                     forHTTPHeaderField: "X-Switcher-Proof")
}

func requestProof(_ request: URLRequest, token: String, seconds: String, nonce: String) -> String {
    var target = request.url?.path ?? "/"
    if let query = request.url?.query { target += "?" + query }
    let body = SHA256.hash(data: request.httpBody ?? Data()).map { String(format: "%02x", $0) }.joined()
    let message = "switcher-proof-v1|\(request.httpMethod ?? "GET")|\(target)|\(body)|\(seconds)|\(nonce)"
    let mac = HMAC<SHA256>.authenticationCode(for: Data(message.utf8), using: SymmetricKey(data: Data(token.utf8)))
    return Data(mac).map { String(format: "%02x", $0) }.joined()
}

// signedBy reports whether a request was signed with token, or, for no
// token, not signed at all: a 401 for a request signed with a token that
// has since been rotated is worth one retry.
func signedBy(_ request: URLRequest, _ token: String?) -> Bool {
    guard let header = request.value(forHTTPHeaderField: "X-Switcher-Proof") else { return token == nil }
    guard let token = token else { return false }
    let parts = header.split(separator: ".").map(String.init)
    guard parts.count == 4 else { return false }
    return requestProof(request, token: token, seconds: parts[1], nonce: parts[2]) == parts[3]
}

// The menu app and server share this local preference file. Consult it at
// delivery time as well as the cached state so a web toggle takes effect
// without waiting for the menu app's next state poll.
func resetAlertsEnabledOnDisk() -> Bool {
    #if SWITCHER_LAYOUT_TEST
    return false
    #else
    let path = NSHomeDirectory() + "/.switcher/settings.json"
    guard let data = try? Data(contentsOf: URL(fileURLWithPath: path)),
          let object = try? JSONSerialization.jsonObject(with: data) as? [String: Any] else { return false }
    return object["reset_notifications"] as? Bool == true
    #endif
}
let launchAgentLabel = "sh.switcher.app"
let launchAgentPath = NSHomeDirectory() + "/Library/LaunchAgents/" + launchAgentLabel + ".plist"
let menuWidth: CGFloat = 340
let edgeInset: CGFloat = 16      // menu-level padding (left + right)
let cardInset: CGFloat = 14      // padding inside cards

struct UsageWindow: Codable, Equatable {
    let label: String
    let used_percent: Int
    let resets_at: Double?
    // A window in money (a Claude Enterprise seat's monthly spend): spent and
    // limit in currency; uncapped means no limit is set.
    var spent: Double? = nil
    var limit: Double? = nil
    var currency: String? = nil
    var uncapped: Bool? = nil
    // Set only on the credits line the menu adds after the windows: its
    // value, the text in the reset column, and the tooltip.
    var menu_value: String? = nil
    var menu_note: String? = nil
    var menu_tip: String? = nil
}

// moneyShort writes an amount short: $12.50, $8,412 (no cents from $100 on);
// exact keeps the cents.
func moneyShort(_ amount: Double, currency: String?, exact: Bool = false) -> String {
    let formatter = NumberFormatter()
    formatter.numberStyle = .currency
    formatter.locale = Locale(identifier: "en_US")
    let code = currency ?? ""
    formatter.currencyCode = code.count == 3 ? code.uppercased() : "USD"
    let fraction = abs(amount - amount.rounded()) >= 0.005
    let cents = exact ? fraction : amount < 100 && fraction
    formatter.minimumFractionDigits = cents ? 2 : 0
    formatter.maximumFractionDigits = cents ? 2 : 0
    return formatter.string(from: NSNumber(value: amount)) ?? String(format: "$%.2f", amount)
}

// usageValueText is a usage line's value: "62% left", "100% left · $0.22"
// for a seat with a spend limit, "∞  $12.50 spent" with none.
func usageValueText(_ window: UsageWindow) -> (text: String, tip: String?) {
    if let text = window.menu_value { return (text, window.menu_tip) }
    let left = max(0, min(100, 100 - window.used_percent))
    if window.uncapped == true {
        let spent = moneyShort(window.spent ?? 0, currency: window.currency)
        return ("∞  \(spent) spent", "\(moneyShort(window.spent ?? 0, currency: window.currency, exact: true)) spent this month, no limit")
    }
    if let limit = window.limit, limit > 0 {
        let spent = window.spent ?? 0
        return ("\(left)% left · \(moneyShort(spent, currency: window.currency))",
                "\(moneyShort(spent, currency: window.currency, exact: true)) of \(moneyShort(limit, currency: window.currency, exact: true)) this month")
    }
    return ("\(left)% left", nil)
}

struct Usage: Codable, Equatable {
    let available: Bool
    let windows: [UsageWindow]?
    var credits: Credits? = nil
}

// Credits is an account's prepaid balance: Codex credits (no currency) or
// Claude usage credits in money, with auto-reload and this month's extra
// usage when known.
struct Credits: Codable, Equatable {
    var balance: Double = 0
    var currency: String? = nil
    var unlimited: Bool? = nil
    var auto_reload: Bool? = nil
    var reload_below: Double? = nil
    var reload_to: Double? = nil
    var expires_at: Double? = nil
    var expiring: Double? = nil
    var month_spent: Double? = nil
    var month_limit: Double? = nil
}

// creditCount writes a whole number of credits: 58,672.
func creditCount(_ value: Double) -> String {
    let formatter = NumberFormatter()
    formatter.numberStyle = .decimal
    formatter.locale = Locale(identifier: "en_US")
    formatter.maximumFractionDigits = 0
    return formatter.string(from: NSNumber(value: max(0, value).rounded())) ?? "\(Int(max(0, value).rounded()))"
}

// creditsLine is the line the menu shows under an account's windows:
// "Credits: 58,672" with "auto-reload off" where the resets are, and the
// rest in the tooltip. nil when the account has no credits.
func creditsLine(_ credits: Credits?) -> UsageWindow? {
    guard let c = credits else { return nil }
    let money = (c.currency ?? "").isEmpty ? nil : c.currency
    let value: String
    if c.unlimited == true {
        value = "unlimited"
    } else if let money {
        value = moneyShort(c.balance, currency: money, exact: true)
    } else {
        value = creditCount(c.balance)
    }
    var tip: [String] = [money == nil ? "\(value) Codex credits" : "\(value) in usage credits"]
    var note: String? = nil
    if let on = c.auto_reload {
        note = on ? "auto-reload on" : "auto-reload off"
        if on, let below = c.reload_below, let to = c.reload_to, below > 0, to > 0 {
            tip.append(money == nil
                ? "Auto-reload to \(creditCount(to)) below \(creditCount(below))"
                : "Auto-reload to \(moneyShort(to, currency: money, exact: true)) below \(moneyShort(below, currency: money, exact: true))")
        } else {
            tip.append(on ? "Auto-reload on" : "Auto-reload off")
        }
    }
    if let money, let spent = c.month_spent {
        if let cap = c.month_limit, cap > 0 {
            tip.append("\(moneyShort(spent, currency: money, exact: true)) of \(moneyShort(cap, currency: money, exact: true)) extra usage this month")
        } else if spent > 0 {
            tip.append("\(moneyShort(spent, currency: money, exact: true)) extra usage this month")
        }
    }
    if let at = c.expires_at, at > 0, let amount = c.expiring, amount > 0 {
        let day = DateFormatter()
        day.dateFormat = "MMM d"
        let what = money == nil ? creditCount(amount) : moneyShort(amount, currency: money, exact: true)
        tip.append("\(what) expire \(day.string(from: Date(timeIntervalSince1970: at)))")
    }
    return UsageWindow(label: "Credits", used_percent: 0, resets_at: nil,
                       menu_value: value, menu_note: note, menu_tip: tip.joined(separator: "\n"))
}

// menuWindows are the lines under an account: its windows, then credits.
func menuWindows(_ account: Account) -> [UsageWindow] {
    (account.usage?.windows ?? []) + [creditsLine(account.usage?.credits)].compactMap { $0 }
}

struct ResetCredits: Codable, Equatable {
    let count: Int
}

func bankedResetText(_ credits: ResetCredits?) -> String? {
    guard let count = credits?.count, count > 0 else { return nil }
    return "⚡ \(count) banked"
}

struct Account: Codable, Equatable {
    let id: String
    let provider: String
    var source: String? = nil
    let email: String
    let plan: String?
    let active: Bool
    let exhausted_until: Double?
    var usage: Usage?
    let reset_credits: ResetCredits?
    var native_switch_available: Bool? = nil
    var native_active: Bool? = nil
    var health: AccountHealth? = nil
    // An account the user made inactive: the menu bar leaves it out.
    var inactive: Bool? = nil
    // The share of the weekly or monthly usage this account keeps, and
    // whether it reached it (Switcher then moves to another account).
    var usage_limit: Int? = nil
    var at_limit: Bool? = nil
    var isLocalAGY: Bool { source == "local_agy" }
    var selected: Bool { isLocalAGY ? true : (native_switch_available == true ? native_active == true : active) }
}

// Usage limits: the windows a limit watches and the shares the menu offers,
// as in the dashboard.
let limitWindowLabels: Set<String> = ["Weekly", "Monthly"]
let limitChoices = [0, 10, 20, 30, 50]

// limitOffered: an account with a weekly or monthly window, or a limit
// already, can keep a share.
func limitOffered(_ account: Account) -> Bool {
    guard !account.isLocalAGY else { return false }
    return (account.usage_limit ?? 0) > 0 || (account.usage?.windows ?? []).contains { limitWindowLabels.contains($0.label) }
}

// The chips for an account: the usual shares, and one set elsewhere (the
// command line, the dashboard) in its place.
func limitChoiceValues(for account: Account) -> [Int] {
    let limit = account.usage_limit ?? 0
    return limitChoices.contains(limit) ? limitChoices : (limitChoices + [limit]).sorted()
}

func limitTip(_ account: Account) -> String {
    guard let limit = account.usage_limit, limit > 0 else { return "Set a usage limit: keep a share of this account for the chat apps" }
    return account.at_limit == true
        ? "Reached its \(limit)% limit: Switcher uses another account when one has room. Click to change"
        : "Keeps \(limit)%: Switcher moves to another account at \(limit)% left. Click to change"
}

struct AccountHealth: Codable, Equatable {
    let condition: String?
}

struct UpdateInfo: Codable, Equatable {
    let latest: String?
    let update_available: Bool?
}

// InstallProgress mirrors the server's update.Progress: the step an install
// is on, how far along it is (0…1) and the bytes downloaded so far.
struct InstallProgress: Codable, Equatable {
    let step: String
    let fraction: Double
    var done: Int64? = nil
    var total: Int64? = nil
}

struct UpdateProgressResponse: Decodable {
    var latest: String? = nil   // the release being installed, after the fresh check
    let install: InstallProgress?
}

func installStepText(_ progress: InstallProgress) -> String {
    switch progress.step {
    case "downloading":
        guard let total = progress.total, total > 0 else { return "Downloading…" }
        let megabytes = { (bytes: Int64) in String(format: "%.1f", Double(bytes) / 1_000_000) }
        return "Downloading · \(megabytes(progress.done ?? 0)) of \(megabytes(total)) MB"
    case "checking": return "Checking the new version"
    case "installing": return "Installing"
    case "restarting": return "Restarting Switcher…"
    default: return "Starting…"
    }
}

// AwakeState mirrors the server's keep-awake state (internal/awake).
struct AwakeState: Codable, Equatable {
    let supported: Bool
    let active: Bool
    var until: Double? = nil
    var lid_active: Bool? = nil
    var lid_ready: Bool? = nil
    var allow_display_sleep: Bool? = nil
    var lid_closed: Bool? = nil
    var battery_floor: Int? = nil
    var ended: String? = nil
    var error: String? = nil
}

// RemoteInfo mirrors /api/state's remote: role "client" while this Mac uses
// its paired host, "local" while it is paired but works on its own.
struct RemoteInfo: Codable, Equatable {
    let role: String?
    var host: String? = nil
    var connected: Bool? = nil
    var away: Bool? = nil           // the host stopped answering; this Mac works alone until it answers
    var host_update: HostUpdateInfo? = nil
}

// HostUpdateInfo is the paired host's Switcher version and update, so this
// Mac can update the host without going to it.
struct HostUpdateInfo: Codable, Equatable {
    var current: String? = nil
    var latest: String? = nil
    var update_available: Bool? = nil
    var remote_update: Bool? = nil   // the host takes updates from here
    var install: HostInstall? = nil
    struct HostInstall: Codable, Equatable {
        let step: String?
        let fraction: Double?
    }
}

func hostUpdateConfirmation(host: String, release: String) -> NSAlert {
    let alert = NSAlert()
    alert.messageText = "Update \(host) to Switcher \(release)?"
    alert.informativeText = "\(host) downloads the release, installs it and restarts. Its tools, and every Mac that uses it, pause for a moment. Nothing changes on this Mac."
    alert.addButton(withTitle: "Cancel")
    alert.addButton(withTitle: "Update")
    alert.buttons[0].keyEquivalent = "\r"
    alert.buttons[1].keyEquivalent = ""
    return alert
}

struct AppState: Codable, Equatable {
    let accounts: [Account]
    let order: [String]?
    let hidden: [String]?
    let version: String?
    let update: UpdateInfo?
    let menu_usage_bars: Bool?
    let reset_notifications: Bool?
    var awake: AwakeState? = nil
    var remote: RemoteInfo? = nil
    var handed_back: Bool? = nil
    // false hides Antigravity's Claude and GPT windows ("C/G ...").
    var antigravity_other_models: Bool? = nil

    func withUpdate(_ info: UpdateInfo) -> AppState {
        AppState(accounts: accounts, order: order, hidden: hidden, version: version,
            update: info, menu_usage_bars: menu_usage_bars, reset_notifications: reset_notifications, awake: awake,
            remote: remote, handed_back: handed_back, antigravity_other_models: antigravity_other_models)
    }

    // withoutInactive leaves out the accounts the user made inactive, and
    // Antigravity's Claude and GPT windows when the settings hide them.
    func withoutInactive() -> AppState {
        let hideOthers = antigravity_other_models == false
        let shown = accounts.filter { $0.inactive != true }.map { account -> Account in
            guard hideOthers, account.provider == "antigravity", let usage = account.usage else { return account }
            var trimmed = account
            trimmed.usage = Usage(available: usage.available,
                                  windows: usage.windows?.filter { !$0.label.hasPrefix("C/G ") },
                                  credits: usage.credits)
            return trimmed
        }
        return AppState(accounts: shown, order: order, hidden: hidden, version: version,
            update: update, menu_usage_bars: menu_usage_bars, reset_notifications: reset_notifications, awake: awake,
            remote: remote, handed_back: handed_back, antigravity_other_models: antigravity_other_models)
    }

    func withAwake(_ state: AwakeState) -> AppState {
        AppState(accounts: accounts, order: order, hidden: hidden, version: version,
            update: update, menu_usage_bars: menu_usage_bars, reset_notifications: reset_notifications, awake: state,
            remote: remote, handed_back: handed_back, antigravity_other_models: antigravity_other_models)
    }

    // The paired host this Mac can use or work without, if any.
    var pairedHost: String? {
        guard let remote = remote, remote.role == "client" || remote.role == "local" else { return nil }
        return remote.host
    }
}

// SystemLoad mirrors GET /api/system: how busy the computer doing the work
// is, this Mac or, while it uses a paired host's accounts, the host.
struct SystemLoad: Codable, Equatable {
    let available: Bool
    var machine: String? = nil
    var remote: Bool? = nil
    var platform: String? = nil
    var reason: String? = nil
    var cpu: Int? = nil
    var cores: Int? = nil
    var memory: Int? = nil
    var memory_used: Double? = nil
    var memory_total: Double? = nil
    var gpu: Int? = nil

    // What decides the card's views; a new reading of the same shape only
    // moves the rings.
    var shape: String { "\(available)|\(remote == true)|\(machine ?? "")|\(gpu != nil)|\(reason ?? "")" }

    func value(_ kind: String) -> Int? {
        switch kind {
        case "cpu": return cpu
        case "memory": return memory
        default: return gpu
        }
    }
}

let loadKinds: [(kind: String, title: String)] = [("cpu", "CPU"), ("memory", "Memory"), ("gpu", "GPU")]

func loadTitle(_ load: SystemLoad) -> String {
    guard load.remote == true else { return "This Mac" }
    if let name = load.machine, !name.isEmpty { return name }
    return "Host"
}

// Load reads calm in the accent colour, busy in amber from 70%, strained in
// red from 90%.
let strainedColor = NSColor(red: 0.88, green: 0.36, blue: 0.30, alpha: 1)
func loadLevelColor(_ percent: Int) -> NSColor {
    percent >= 90 ? strainedColor : percent >= 70 ? warnColor : accentColor
}

func gigabytesText(_ bytes: Double) -> String {
    let gb = bytes / 1_073_741_824
    return gb >= 100 ? String(format: "%.0f", gb) : String(format: "%.1f", gb)
}

func loadDetail(_ kind: String, _ load: SystemLoad) -> String {
    switch kind {
    case "cpu":
        guard let cores = load.cores, cores > 0 else { return "" }
        return "\(cores) cores"
    case "memory":
        guard let used = load.memory_used, let total = load.memory_total, total > 0 else { return "" }
        return "\(gigabytesText(used)) of \(gigabytesText(total)) GB"
    default:
        return ""
    }
}

func loadReasonText(_ load: SystemLoad) -> String {
    let host = load.machine.flatMap { $0.isEmpty ? nil : $0 } ?? "the host"
    switch load.reason {
    case "unreachable": return "Can't reach \(host) right now"
    case "update": return "Update \(host) to see its load"
    default: return "Load readings are not available here"
    }
}

// FleetMachine mirrors one computer of GET /api/system/fleet: this Mac, the
// host whose accounts it uses, or another computer paired with that host.
// Each sends its load to the host, so every menu can show all of them.
struct FleetMachine: Codable, Equatable {
    let id: String                  // "self", "host" or a paired computer's id
    var role: String? = nil         // "host", "device" or none
    var this: Bool? = nil
    var machine: String? = nil
    var platform: String? = nil
    let available: Bool
    var reason: String? = nil       // "offline", "waiting", "unreachable", "update", "unsupported"
    var cpu: Int? = nil
    var cores: Int? = nil
    var memory: Int? = nil
    var memory_used: Double? = nil
    var memory_total: Double? = nil
    var gpu: Int? = nil
    var seen_at: Double? = nil
    var menu: Bool? = nil           // the menu shows it

    var load: SystemLoad {
        SystemLoad(available: available, machine: machine, remote: id != "self", platform: platform, reason: reason,
            cpu: cpu, cores: cores, memory: memory, memory_used: memory_used, memory_total: memory_total, gpu: gpu)
    }
}

// LoadFleet mirrors GET /api/system/fleet: every computer, which ones the
// menu shows (chosen in the dashboard's Settings), and in which layout.
struct LoadFleet: Codable, Equatable {
    let machines: [FleetMachine]
    var layout: String? = nil       // "auto", "rings", "rows" or "peak"
    var auto: Bool? = nil

    var shown: [FleetMachine] { machines.filter { $0.menu == true } }

    // Automatic draws rings for one computer and rows for more; busiest
    // of one computer is that computer's rings.
    var resolvedLayout: String {
        let count = shown.count
        switch layout ?? "auto" {
        case "rings": return "rings"
        case "rows": return "rows"
        case "peak": return count > 1 ? "peak" : "rings"
        default: return count > 1 ? "rows" : "rings"
        }
    }

    // What decides the section's views: a new reading of the same shape
    // only moves the rings and bars.
    var shape: String {
        let parts = shown.map { m in
            "\(m.id)|\(m.machine ?? "")|\(m.available)|\(m.reason ?? "")|\(m.role ?? "")|\(m.gpu != nil)"
        }
        return resolvedLayout + "#" + parts.joined(separator: ";")
    }
}

func fleetName(_ m: FleetMachine) -> String {
    if let name = m.machine, !name.isEmpty { return name }
    if m.id == "self" { return "This Mac" }
    return m.role == "host" ? "Host" : "Computer"
}

// fleetTag is the small word after a name: which one is this Mac, and
// which one is the host.
func fleetTag(_ m: FleetMachine) -> String? {
    if m.id == "self" { return m.role == "host" ? "this · host" : "this" }
    return m.role == "host" ? "host" : nil
}

// A Linux computer is a server; a Mac a laptop.
func fleetSymbol(_ m: FleetMachine) -> String {
    m.platform == "linux" ? "server.rack" : "laptopcomputer"
}

func agoText(_ seconds: Double) -> String {
    let s = max(0, seconds)
    if s < 90 { return "just now" }
    if s < 3600 { return "\(Int((s / 60).rounded())) min ago" }
    if s < 86400 { return "\(Int((s / 3600).rounded())) h ago" }
    return "\(Int((s / 86400).rounded())) d ago"
}

// fleetOffText says in a few words why a computer has no reading;
// fleetOffTip says it in full.
func fleetOffText(_ m: FleetMachine, now: Double = Date().timeIntervalSince1970) -> String {
    switch m.reason {
    case "offline":
        guard let seen = m.seen_at, seen > 0 else { return "Offline" }
        return "Offline · seen \(agoText(now - seen))"
    case "waiting": return "Waiting for its first reading"
    case "unreachable": return "Not answering"
    case "update": return "Needs a newer Switcher"
    default: return "No readings here"
    }
}

func fleetOffTip(_ m: FleetMachine) -> String {
    let name = fleetName(m)
    switch m.reason {
    case "offline": return "\(name) stopped sending its load: it may be asleep, offline or quit."
    case "waiting": return "\(name) sends its load once it is on and runs Switcher 1.52 or later."
    case "unreachable": return "Can't reach \(name) right now."
    case "update": return "Update \(name) to see every computer's load."
    default: return "\(name) has no load readings."
    }
}

// fleetKinds are the columns for some computers: without a graphics
// reading among them, the GPU is left out rather than shown empty.
func fleetKinds(_ machines: [FleetMachine]) -> [(kind: String, title: String)] {
    let gpu = machines.contains { $0.available && $0.gpu != nil }
    return loadKinds.filter { $0.kind != "gpu" || gpu }
}

func fleetValue(_ m: FleetMachine, _ kind: String) -> Int? {
    guard m.available else { return nil }
    return m.load.value(kind).map { max(0, min(100, $0)) }
}

// fleetPeak is the busiest reading of each kind, and the computer it is on.
func fleetPeak(_ machines: [FleetMachine]) -> [String: (value: Int, machine: FleetMachine)] {
    var out: [String: (value: Int, machine: FleetMachine)] = [:]
    for (kind, _) in fleetKinds(machines) {
        for m in machines {
            guard let v = fleetValue(m, kind) else { continue }
            if let best = out[kind], best.value >= v { continue }
            out[kind] = (v, m)
        }
    }
    return out
}

// Keep-awake chips: label and minutes, 0 meaning until turned off.
let awakePresets: [(label: String, minutes: Int)] = [
    ("15m", 15), ("30m", 30), ("1h", 60), ("2h", 120), ("4h", 240), ("8h", 480), ("∞", 0),
]

private let awakeTimeFormatter: DateFormatter = {
    let formatter = DateFormatter()
    formatter.dateStyle = .none
    formatter.timeStyle = .short
    return formatter
}()

func awakeClock(_ date: Date) -> String { awakeTimeFormatter.string(from: date) }

func awakeStatusText(_ state: AwakeState) -> String {
    guard state.active else { return "Keep the Mac awake" }
    guard let until = state.until else { return "Active until you turn it off" }
    let left = resetRemaining(until) ?? "under a minute"
    return "Until \(awakeClock(Date(timeIntervalSince1970: until))) · \(left) left"
}

// What the closed Keep awake header says, and whether it reads as on.
func awakeSummary(_ state: AwakeState) -> (text: String, on: Bool) {
    if let error = state.error, !error.isEmpty { return ("Needs attention", false) }
    guard state.active else { return ("Off", false) }
    guard let until = state.until else { return ("On", true) }
    return ("On · " + (resetRemaining(until) ?? "under a minute") + " left", true)
}

func awakeLidSubtitle(_ state: AwakeState) -> String {
    if state.lid_active == true { return "Sleep fully disabled. Mind the power" }
    if state.lid_closed == true {
        if !state.active { return "Starts with keep awake" }
        return (state.error ?? "").isEmpty ? "Sleep is already off, set by another app" : "The closed lid did not apply"
    }
    return state.lid_ready == true ? "Closing the lid sleeps the Mac" : "Asks for your password once"
}

func awakeNotice(_ state: AwakeState) -> String? {
    if let error = state.error, !error.isEmpty { return error }
    guard !state.active else { return nil }
    switch state.ended {
    case "time": return "Time is up. The Mac sleeps normally again."
    case "battery": return "Stopped at low battery. The Mac sleeps normally again."
    default: return nil
    }
}

// The next whole hours, for "Until…".
func awakeUntilChoices(now: Date = Date(), count: Int = 7) -> [Date] {
    let calendar = Calendar.current
    guard let hour = calendar.dateInterval(of: .hour, for: now)?.start else { return [] }
    return (1...count).compactMap { calendar.date(byAdding: .hour, value: $0, to: hour) }
}

private let resetPrefix = "sh.switcher.reset."
private let resetCatchupInterval: TimeInterval = 24 * 3600
private let resetRolloverLead: TimeInterval = 5 * 60

struct ResetAlert: Codable, Equatable {
    let id: String
    let accountID: String
    let providerID: String
    let provider: String
    let window: String
    let date: Date
}

struct ResetAlertLedger: Codable, Equatable {
    let alerts: [ResetAlert]
    let deliveredIDs: [String]
}

struct ResetAlertPermission: Equatable {
    let message: String
    let canSend: Bool
    var short: String = ""   // the few words the menu's alerts row has room for
}

func resetAlertPermission(_ status: UNAuthorizationStatus, alertSetting: UNNotificationSetting,
                          alertStyle: UNAlertStyle, centerSetting: UNNotificationSetting) -> ResetAlertPermission {
    switch status {
    case .authorized where alertSetting == .enabled && alertStyle != .none:
        return ResetAlertPermission(message: "macOS allows banners (Focus may silence)", canSend: true, short: "Banners allowed")
    case .authorized where centerSetting == .enabled:
        return ResetAlertPermission(message: "Reset alerts go to Notification Center", canSend: true, short: "Notification Center only")
    case .authorized:
        return ResetAlertPermission(message: "Reset alerts hidden in macOS Settings", canSend: false, short: "Hidden in macOS Settings")
    case .provisional where centerSetting == .enabled:
        return ResetAlertPermission(message: "Reset alerts delivered quietly by macOS", canSend: true, short: "Delivered quietly")
    case .provisional:
        return ResetAlertPermission(message: "Reset alerts hidden in macOS Settings", canSend: false, short: "Hidden in macOS Settings")
    case .denied:
        return ResetAlertPermission(message: "Reset alerts blocked in macOS Settings", canSend: false, short: "Blocked in macOS Settings")
    case .notDetermined:
        return ResetAlertPermission(message: "Waiting for notification permission", canSend: false, short: "Waiting for permission")
    @unknown default:
        return ResetAlertPermission(message: "Check macOS notification permission", canSend: false, short: "Check macOS Settings")
    }
}

func resetAlertPermission(_ settings: UNNotificationSettings) -> ResetAlertPermission {
    resetAlertPermission(settings.authorizationStatus, alertSetting: settings.alertSetting,
        alertStyle: settings.alertStyle, centerSetting: settings.notificationCenterSetting)
}

func sendTestResetAlert(completion: @escaping (String?) -> Void) {
    #if SWITCHER_LAYOUT_TEST
    completion("Notification delivery disabled in fixtures")
    #else
    guard resetAlertsEnabledOnDisk() else {
        completion("Enable reset alerts in Switcher Settings first")
        return
    }
    let center = UNUserNotificationCenter.current()
    center.getNotificationSettings { settings in
        let permission = resetAlertPermission(settings)
        guard permission.canSend, resetAlertsEnabledOnDisk() else {
            completion(permission.canSend ? "Reset alerts were turned off" : permission.message)
            return
        }
        let content = UNMutableNotificationContent()
        content.title = "Switcher reset alert test"
        content.body = "Switcher can send macOS notifications."
        content.sound = .default
        center.add(UNNotificationRequest(identifier: "sh.switcher.test." + UUID().uuidString,
            content: content, trigger: nil)) { error in completion(error?.localizedDescription) }
    }
    #endif
}

func loadResetAlertLedger(at url: URL) throws -> ResetAlertLedger {
    guard FileManager.default.fileExists(atPath: url.path) else {
        return ResetAlertLedger(alerts: [], deliveredIDs: [])
    }
    let decoder = JSONDecoder()
    decoder.dateDecodingStrategy = .secondsSince1970
    return try decoder.decode(ResetAlertLedger.self, from: Data(contentsOf: url))
}

func saveResetAlertLedger(_ ledger: ResetAlertLedger, at url: URL) throws {
    let encoder = JSONEncoder()
    encoder.dateEncodingStrategy = .secondsSince1970
    try encoder.encode(ledger).write(to: url, options: .atomic)
    try FileManager.default.setAttributes([.posixPermissions: 0o600], ofItemAtPath: url.path)
}

func desiredResetAlerts(_ state: AppState, now: Date = Date()) -> [ResetAlert] {
    guard state.reset_notifications == true else { return [] }
    let end = now.addingTimeInterval(30 * 86400)
    var alerts: [ResetAlert] = []
    for account in state.accounts where account.usage?.available == true {
        for (index, window) in (account.usage?.windows ?? []).enumerated() {
            guard let seconds = window.resets_at else { continue }
            let date = Date(timeIntervalSince1970: seconds)
            guard date > now && date <= end else { continue }
            alerts.append(ResetAlert(id: resetPrefix + account.id + ".\(index).\(Int(seconds))",
                accountID: account.id, providerID: account.provider,
                provider: providerNames[account.provider] ?? account.provider, window: window.label, date: date))
        }
    }
    return Array(alerts.sorted { $0.date == $1.date ? $0.id < $1.id : $0.date < $1.date }.prefix(32))
}

// A provider can roll a used window to the next period before the menu's
// timer runs. Keep an alert near its reported time while the same account
// and window still exist, even if usage is already back to zero.
func reconciledResetAlerts(_ previous: [ResetAlert], state: AppState, now: Date) -> [ResetAlert] {
    guard state.reset_notifications == true else { return [] }
    let upcoming = desiredResetAlerts(state, now: now)
    let carried = previous.filter { alert in
        let delay = now.timeIntervalSince(alert.date)
        guard delay >= -resetRolloverLead && delay < resetCatchupInterval,
              let account = state.accounts.first(where: { $0.id == alert.accountID && $0.provider == alert.providerID }) else {
            return false
        }
        // An unavailable usage response cannot revoke an already planned
        // reset. A successful response that removed the window can.
        guard account.usage?.available == true else { return true }
        return (account.usage?.windows ?? []).contains { $0.label == alert.window }
    }
    let carriedIDs = Set(carried.map(\.id))
    return Array((carried + upcoming.filter { !carriedIDs.contains($0.id) }).prefix(32))
}

func dueResetAlerts(_ alerts: [ResetAlert], now: Date, delivered: Set<String>, sending: Set<String>) -> [ResetAlert] {
    alerts.filter { alert in
        let delay = now.timeIntervalSince(alert.date)
        return delay >= 0 && delay < resetCatchupInterval && !delivered.contains(alert.id) && !sending.contains(alert.id)
    }
}

func recordDeliveredResetAlert(_ id: String, alerts: inout [ResetAlert], delivered: inout Set<String>) {
    delivered.insert(id)
    alerts.removeAll { $0.id == id }
}

let providerNames = ["codex": "Codex", "claude": "Claude", "grok": "Grok", "opencode": "OpenCode",
    "antigravity": "Antigravity", "gemini": "Gemini", "copilot": "Copilot"]
let planNames = ["claude_max_5x": "Max", "claude_max_20x": "Ultra", "claude_max": "Max", "claude_pro": "Pro",
    "max": "Max", "pro": "Pro 20x", "prolite": "Pro 5x", "plus": "Plus", "go": "Go", "free": "Free",
    "team": "Team", "business": "Business", "enterprise": "Enterprise", "edu": "Edu",
    "google_ai_pro": "AI Pro", "google_ai_ultra": "AI Ultra",
    "copilot_pro": "Pro", "copilot_pro_plus": "Pro+", "copilot_business": "Business", "copilot_enterprise": "Enterprise",
    "copilot_free": "Free"]

// planLabel names an account's plan. A plan Switcher does not know yet
// still shows, tidied, so a new tier never leaves the row blank.
func planLabel(_ plan: String?) -> String? {
    guard let plan = plan?.trimmingCharacters(in: .whitespacesAndNewlines), !plan.isEmpty else { return nil }
    return planNames[plan] ?? plan.replacingOccurrences(of: "_", with: " ").capitalized
}

// Palette mirrors the web app's light and dark tokens (web/style.css).
// Layer colours cannot be dynamic NSColors, so the menu picks a palette from
// the effective appearance every time it is rebuilt.
struct Palette {
    let ink: NSColor
    let dim: NSColor
    let accent: NSColor
    let surface: NSColor
    let border: NSColor
    let hover: NSColor
    let dark: Bool

    static let light = Palette(
        ink: NSColor(hex: 0x17191d), dim: NSColor(hex: 0x7a818c), accent: NSColor(hex: 0x2f9e5f),
        surface: NSColor(hex: 0xffffff), border: NSColor(hex: 0xe4e4e8),
        hover: NSColor.black.withAlphaComponent(0.05), dark: false)
    static let dark = Palette(
        ink: NSColor(hex: 0xf5f5f5), dim: NSColor(hex: 0xa3a3a3), accent: NSColor(hex: 0x3fb96f),
        surface: NSColor(hex: 0x151515), border: NSColor(hex: 0x242424),
        hover: NSColor.white.withAlphaComponent(0.06), dark: true)

    static func current() -> Palette {
        let appearance = NSApp?.effectiveAppearance ?? NSAppearance.currentDrawing()
        return appearance.bestMatch(from: [.darkAqua, .aqua]) == .darkAqua ? dark : light
    }
}

extension NSColor {
    convenience init(hex: Int) {
        self.init(red: CGFloat((hex >> 16) & 0xff) / 255, green: CGFloat((hex >> 8) & 0xff) / 255,
            blue: CGFloat(hex & 0xff) / 255, alpha: 1)
    }
}

var palette = Palette.current()
var inkColor: NSColor { palette.ink }
var dimColor: NSColor { palette.dim }
var accentColor: NSColor { palette.accent }
var surfaceColor: NSColor { palette.surface }
var cardBorderColor: NSColor { palette.border }
let warnColor = NSColor(red: 0.85, green: 0.64, blue: 0.31, alpha: 1)

func label(_ text: String, font: NSFont, color: NSColor) -> NSTextField {
    let field = NSTextField(labelWithString: text)
    field.font = font
    field.textColor = color
    field.lineBreakMode = .byTruncatingTail
    field.alignment = .left
    return field
}

let centeredParagraph: NSParagraphStyle = {
    let style = NSMutableParagraphStyle()
    style.alignment = .center
    return style
}()

func cardView(width: CGFloat, height: CGFloat) -> NSView {
    let card = HoverCard(frame: NSRect(x: 0, y: 0, width: width, height: height))
    card.wantsLayer = true
    card.layer?.backgroundColor = surfaceColor.cgColor
    card.layer?.borderColor = cardBorderColor.cgColor
    card.layer?.borderWidth = 1
    card.layer?.cornerRadius = 10
    card.layer?.masksToBounds = true
    return card
}

func sectionHead(_ providerID: String, contentWidth: CGFloat, syncPhase: String = "idle", onSync: (() -> Void)? = nil) -> NSView {
    let head = NSView(frame: NSRect(x: 0, y: 0, width: menuWidth, height: 32))
    let logo = NSImageView(frame: NSRect(x: edgeInset, y: 5, width: 22, height: 22))
    logo.imageScaling = .scaleProportionallyUpOrDown
    logo.image = providerLogoImage(providerID)
    logo.contentTintColor = inkColor
    let name = label(providerNames[providerID] ?? providerID,
        font: NSFont.systemFont(ofSize: 13, weight: .semibold), color: inkColor)
    let nameWidth = providerID == "claude"
        ? ceil(textWidth(name.stringValue, font: name.font!)) : contentWidth - 32
    name.frame = NSRect(x: edgeInset + 22 + 10, y: 8, width: nameWidth, height: 16)
    head.addSubview(logo)
    head.addSubview(name)
    if providerID == "claude" {
        let button = ClaudeSyncButton(phase: syncPhase, onSync: onSync)
        button.frame = NSRect(x: name.frame.maxX + 6, y: 3, width: 26, height: 26)
        head.addSubview(button)
    }
    return head
}

// A native secondary button with a small progress indicator. Unlike the
// usage refresh animation, its busy state lasts for the actual request.
final class ClaudeSyncButton: NSButton {
    private let onSync: (() -> Void)?
    private var tracking: NSTrackingArea?
    init(phase: String, onSync: (() -> Void)?) {
        self.onSync = onSync
        super.init(frame: NSRect(x: 0, y: 0, width: 26, height: 26))
        isBordered = false
        title = ""
        setAccessibilityLabel("Sync Claude Code sessions between accounts")
        toolTip = "Sync Claude Code sessions between accounts\nConfirmation required: this closes and reopens Claude Desktop."
        target = self
        action = #selector(clicked)
        wantsLayer = true
        layer?.cornerRadius = 7
        let symbol = phase == "success" ? "checkmark" : phase == "error" ? "exclamationmark.circle" : "arrow.left.arrow.right"
        image = NSImage(systemSymbolName: symbol, accessibilityDescription: nil)
        symbolConfiguration = NSImage.SymbolConfiguration(pointSize: 13, weight: .medium)
        contentTintColor = phase == "success" ? accentColor : phase == "error" ? NSColor.systemRed : dimColor
        isEnabled = phase != "running"
        if phase == "running" {
            image = nil
            let spinner = NSProgressIndicator(frame: NSRect(x: 6, y: 6, width: 14, height: 14))
            spinner.style = .spinning
            spinner.controlSize = .small
            spinner.startAnimation(nil)
            addSubview(spinner)
            setAccessibilityValue("Syncing")
        }
    }
    required init?(coder: NSCoder) { fatalError("unused") }
    override func updateTrackingAreas() {
        super.updateTrackingAreas()
        if let tracking = tracking { removeTrackingArea(tracking) }
        tracking = NSTrackingArea(rect: bounds, options: [.mouseEnteredAndExited, .activeAlways, .inVisibleRect], owner: self)
        if let tracking = tracking { addTrackingArea(tracking) }
    }
    override func mouseEntered(with event: NSEvent) { if isEnabled { layer?.backgroundColor = palette.hover.cgColor } }
    override func mouseExited(with event: NSEvent) { layer?.backgroundColor = NSColor.clear.cgColor }
    @objc private func clicked() { onSync?() }
}

struct ClaudeSyncResponse: Decodable {
    let detail: String?
    let error: String?
    let details: String?
    let result: SyncResult?
    struct SyncResult: Decodable { let backup: String? }
}

// StateChanges is Switcher's answer to a wait on api/state/changes.
struct StateChanges: Decodable {
    let etag: String
    let changed: Bool
}

struct AccountActivationResponse: Decodable {
    let error: String?
    let details: String?
    let backup: String?
    let native: NativeResult?
    struct NativeResult: Decodable { let message: String? }
}

// handBackConfirmation asks before the hand-back switch changes how this
// Mac's tools are routed, either way. Only this Mac's Switcher changes; a
// paired host is named so nobody takes it for the host's switch.
func handBackConfirmation(on: Bool, host: String?) -> NSAlert {
    let alert = NSAlert()
    let only = "Only this Mac's Switcher changes" + (host.map { "; \($0)'s Switcher stays as it is" } ?? "") + "."
    if on {
        alert.messageText = "Hand this Mac's tools back to their providers?"
        alert.informativeText = only + " Codex gets its previous provider back, Claude Desktop its settings, and this Mac stops sharing"
            + (host.map { " and stops using \($0)'s accounts" } ?? "")
            + ". Claude Code and Codex keep a login of their own. Switcher then routes nothing and uses none of its accounts until you set it up again."
    } else {
        alert.messageText = "Set Switcher up again on this Mac?"
        alert.informativeText = only + " Codex and Claude Desktop go through Switcher again and it uses its accounts again, as before the hand-back. Restart Claude Desktop afterwards."
    }
    alert.addButton(withTitle: "Cancel")
    alert.addButton(withTitle: on ? "Hand back" : "Set up again")
    alert.buttons[0].keyEquivalent = "\r"
    alert.buttons[1].keyEquivalent = ""
    return alert
}

func claudeSyncConfirmation() -> NSAlert {
    let alert = NSAlert()
    alert.messageText = "Sync Claude Code sessions?"
    alert.informativeText = "This will close and reopen Claude Desktop, even if it is running in the background. Finish any active work first. Switcher will back up the Desktop session indexes and copy only missing session pointers between accounts. Existing records and conversation transcripts stay unchanged."
    alert.addButton(withTitle: "Cancel")
    alert.addButton(withTitle: "Sync sessions")
    alert.buttons[0].keyEquivalent = "\r"
    alert.buttons[1].keyEquivalent = ""
    return alert
}

// Copilot's single-path mark and Grok's glyph follow the current palette;
// other provider marks retain their own colours.
func logoUsesTemplate(_ providerID: String) -> Bool {
    providerID == "grok" || providerID == "copilot"
}

// providerLogoImage loads the same provider marks used by the web app.
func providerLogoImage(_ providerID: String) -> NSImage? {
    let key = "\(providerID)|\(palette.dark)" as NSString
    if let cached = menuLogoCache.object(forKey: key) { return cached }
    guard let url = Bundle.main.url(forResource: providerID, withExtension: "svg") else {
        return nil
    }
    guard let image = NSImage(contentsOf: url) else { return nil }
    image.isTemplate = logoUsesTemplate(providerID)
    let result = providerID == "opencode" && palette.dark
        ? invertedImage(image, size: NSSize(width: 22, height: 22)) ?? image : image
    menuLogoCache.setObject(result, forKey: key)
    return result
}

private let menuImageContext = CIContext()
private let menuLogoCache: NSCache<NSString, NSImage> = {
    let cache = NSCache<NSString, NSImage>(); cache.countLimit = 32; return cache
}()
private let menuBlurCache: NSCache<NSString, NSImage> = {
    let cache = NSCache<NSString, NSImage>(); cache.countLimit = 128; cache.totalCostLimit = 8 * 1024 * 1024; return cache
}()
private let menuTextWidths: NSCache<NSString, NSNumber> = {
    let cache = NSCache<NSString, NSNumber>(); cache.countLimit = 512; return cache
}()
private let menuResetFormatter = DateFormatter()
private var menuResetFormatKey = ""

// invertedImage renders an image and inverts its colours (dark mode
// counterpart of the web app's CSS invert on the OpenCode mark).
func invertedImage(_ image: NSImage, size: NSSize) -> NSImage? {
    let view = NSImageView(frame: NSRect(origin: .zero, size: size))
    view.image = image
    view.imageScaling = .scaleProportionallyUpOrDown
    guard let rep = renderBitmap(view), let cg = rep.cgImage,
          let filter = CIFilter(name: "CIColorInvert") else { return nil }
    let input = CIImage(cgImage: cg)
    filter.setValue(input, forKey: kCIInputImageKey)
    // Invert colour only; keep the original alpha so transparent areas stay transparent.
    guard let inverted = filter.outputImage,
          let masked = CIFilter(name: "CIBlendWithAlphaMask", parameters: [
              kCIInputImageKey: inverted, kCIInputBackgroundImageKey: CIImage.empty(), kCIInputMaskImageKey: input,
          ])?.outputImage,
          let result = menuImageContext.createCGImage(masked, from: input.extent) else { return nil }
    return NSImage(cgImage: result, size: size)
}

// resetRemaining renders the countdown until a usage window resets, the
// same formatting the web app uses: 38m, 6h 12m, or 2d 3h. Nil when there
// is no reset time or it has already passed.
func resetRemaining(_ untilUnix: Double?) -> String? {
    guard let until = untilUnix, until > 0 else { return nil }
    let ms = until * 1000 - Date().timeIntervalSince1970 * 1000
    if ms <= 0 { return nil }
    let m = Int(ms / 60000)
    if m < 60 { return "\(m)m" }
    let h = m / 60
    if h < 24 { return "\(h)h \(m % 60)m" }
    let d = h / 24
    return "\(d)d \(h % 24)h"
}

func exactResetTime(_ untilUnix: Double?) -> String? {
    guard let untilUnix = untilUnix, untilUnix.isFinite,
          untilUnix > Date().timeIntervalSince1970 else { return nil }
    let formatter = menuResetFormatter
    let formatKey = Locale.current.identifier + "|" + TimeZone.current.identifier
    if menuResetFormatKey != formatKey {
        formatter.locale = .current
        formatter.dateStyle = .full
        formatter.timeStyle = .full
        formatter.timeZone = .current
        menuResetFormatKey = formatKey
    }
    let date = Date(timeIntervalSince1970: untilUnix)
    let offset = TimeZone.current.secondsFromGMT(for: date)
    let sign = offset >= 0 ? "+" : "-"
    let hours = abs(offset) / 3600
    let minutes = abs(offset) % 3600 / 60
    return "Provider-reported reset: " + formatter.string(from: date) +
        String(format: " (UTC%@%02d:%02d)", sign, hours, minutes)
}

// textWidth measures the frame width a label needs for a string, using a
// real NSTextField so the field's own padding is included.
func textWidth(_ text: String, font: NSFont) -> CGFloat {
    let key = String(reflecting: [text, font.fontName, String(describing: font.pointSize),
        String(describing: font.fontDescriptor.object(forKey: .traits))]) as NSString
    if let cached = menuTextWidths.object(forKey: key) { return CGFloat(cached.doubleValue) }
    let probe = NSTextField(labelWithString: text)
    probe.font = font
    probe.sizeToFit()
    let width = ceil(probe.frame.width) + 2
    menuTextWidths.setObject(NSNumber(value: Double(width)), forKey: key)
    return width
}

struct UsageLineLayout {
    let label: NSRect
    let value: NSRect
    let reset: NSRect?
    let resetText: String?
    let bar: NSRect?
}

struct UsageLayout {
    let lines: [UsageLineLayout]
    let checkmark: NSRect
}

// Layout is shared by rendering and a geometry check. All frames use the
// account row's coordinates so title actions and usage lines can be checked
// for collisions before views are created.
func usageLayout(windows: [UsageWindow], titleY: CGFloat,
                 lineWidth: CGFloat, contentWidth: CGFloat, textX: CGFloat,
                 cardInset: CGFloat, lineHeight: CGFloat, titleGap: CGFloat,
                 showBars: Bool) -> UsageLayout {
    let usageFont = NSFont.systemFont(ofSize: 11)
    let valueFont = NSFont.monospacedDigitSystemFont(ofSize: 11, weight: .regular)
    let resetFont = NSFont.systemFont(ofSize: 10.5)
    let resetTexts = windows.map { $0.menu_note ?? resetRemaining($0.resets_at).map { "↻ " + $0 } }
    let resetColumn = resetTexts.compactMap { $0 }
        .map { textWidth($0, font: resetFont) }.max() ?? 0
    let resetSpace = resetColumn > 0 ? resetColumn + 12 : 0
    let minValueWidth = textWidth("100% left", font: valueFont)
    let maxLabelWidth = max(0, lineWidth - 5 - resetSpace - minValueWidth)
    let labelColumn = min(windows.map { textWidth($0.label + ":", font: usageFont) }.max() ?? 0,
                          maxLabelWidth)
    // A tiny indicator fits before the percentage without increasing row
    // height. If a provider supplies a longer window label, keep the text
    // legible and omit the bar for that account instead of squeezing it.
    let barWidth: CGFloat = 38
    let barGap: CGFloat = 8
    let valueSpace = lineWidth - labelColumn - 5 - resetSpace
    let barsFit = showBars && valueSpace >= barWidth + barGap + minValueWidth
    var usageY = titleY - titleGap - lineHeight
    let lines = resetTexts.map { reset -> UsageLineLayout in
        let valueX = textX + labelColumn + 5 + (barsFit ? barWidth + barGap : 0)
        let line = UsageLineLayout(
            label: NSRect(x: textX, y: usageY, width: labelColumn, height: lineHeight),
            value: NSRect(x: valueX, y: usageY,
                          width: valueSpace - (barsFit ? barWidth + barGap : 0),
                          height: lineHeight),
            reset: reset.map { _ in NSRect(x: contentWidth - cardInset - resetColumn,
                                          y: usageY + 0.5, width: resetColumn, height: lineHeight) },
            resetText: reset,
            bar: barsFit ? NSRect(x: textX + labelColumn + 5, y: usageY + (lineHeight - 3) / 2,
                                  width: barWidth, height: 3) : nil)
        usageY -= lineHeight
        return line
    }
    // Keep the active mark on the account title line, above every usage
    // row, rather than centering it over a countdown.
    let checkmark = NSRect(x: contentWidth - cardInset - 14, y: titleY + 0.5,
                           width: 14, height: 14)
    return UsageLayout(lines: lines, checkmark: checkmark)
}

// ClickableRow is one account line. Hover state is driven by the card
// that contains it (see HoverCard), so rows can never get out of sync.
final class ClickableRow: NSView {
    var onClicked: (() -> Void)?
    var onHover: ((Bool) -> Void)?
    private(set) var hovered = false

    override init(frame: NSRect) {
        super.init(frame: frame)
        wantsLayer = true
        layer?.cornerRadius = 8
        layer?.masksToBounds = true
    }

    required init?(coder: NSCoder) { fatalError("unused") }

    func setHovered(_ value: Bool) {
        guard value != hovered else { return }
        hovered = value
        layer?.backgroundColor = value ? palette.hover.cgColor : NSColor.clear.cgColor
        onHover?(value)
    }

    override func mouseDown(with event: NSEvent) {
        if let handler = onClicked { handler() }
    }

    // VoiceOver presses it as a click does.
    override func accessibilityPerformPress() -> Bool {
        guard let handler = onClicked else { return false }
        handler()
        return true
    }
}

// HoverCard holds account rows. Hover is not driven by AppKit tracking
// areas (menus drop and reorder enter/exit events); the delegate polls the
// cursor while the menu is open and calls updateHover.
final class HoverCard: NSView {
    private func rows() -> [ClickableRow] { subviews.compactMap { $0 as? ClickableRow } }

    func updateHover(screenPoint: NSPoint) {
        guard let window = window else { return }
        let point = convert(window.convertPoint(fromScreen: screenPoint), from: nil)
        for row in rows() { row.setHovered(row.frame.contains(point)) }
    }

    func clearHover() { rows().forEach { $0.setHovered(false) } }
}

// renderBitmap draws a view into a Retina bitmap so it can be turned into a
// static image (used for the blurred email and the spinner icon).
func renderBitmap(_ view: NSView) -> NSBitmapImageRep? {
    let size = view.bounds.size
    guard let rep = NSBitmapImageRep(bitmapDataPlanes: nil, pixelsWide: Int(size.width * 2), pixelsHigh: Int(size.height * 2),
        bitsPerSample: 8, samplesPerPixel: 4, hasAlpha: true, isPlanar: false,
        colorSpaceName: .deviceRGB, bytesPerRow: 0, bitsPerPixel: 0) else { return nil }
    rep.size = size
    view.cacheDisplay(in: view.bounds, to: rep)
    return rep
}

// blurredImage renders a label once through CIGaussianBlur. Same privacy
// pattern as the web app: unreadable until hovered.
let blurRadius: Double = 5

func blurredImage(of field: NSTextField) -> NSImage? {
    let key = String(reflecting: [field.stringValue, String(describing: field.bounds.size),
        field.font?.fontName ?? "", String(describing: field.font?.pointSize),
        String(describing: field.font?.fontDescriptor.object(forKey: .traits)),
        String(describing: field.textColor?.usingColorSpace(.deviceRGB)), String(palette.dark), "scale=2"]) as NSString
    if let cached = menuBlurCache.object(forKey: key) { return cached }
    guard let rep = renderBitmap(field), let cg = rep.cgImage else { return nil }
    let input = CIImage(cgImage: cg)
    guard let clamp = CIFilter(name: "CIAffineClamp"), let blur = CIFilter(name: "CIGaussianBlur") else { return nil }
    clamp.setValue(input, forKey: kCIInputImageKey)
    clamp.setValue(CGAffineTransform.identity, forKey: kCIInputTransformKey)
    blur.setValue(clamp.outputImage, forKey: kCIInputImageKey)
    blur.setValue(blurRadius * 2, forKey: kCIInputRadiusKey) // radius in 2x pixels
    guard let output = blur.outputImage?.cropped(to: input.extent),
          let result = menuImageContext.createCGImage(output, from: input.extent) else { return nil }
    let image = NSImage(cgImage: result, size: field.bounds.size)
    menuBlurCache.setObject(image, forKey: key, cost: result.bytesPerRow * result.height)
    return image
}

// BlurredLabel stacks a blurred snapshot above the real label and
// cross-fades layer opacity on hover. Layer animations are used on purpose:
// AppKit's animator() stalls inside the menu tracking run loop.
final class BlurredLabel: NSView {
    private let veil = NSImageView()
    private let field: NSTextField

    init(field: NSTextField) {
        self.field = field
        super.init(frame: field.frame)
        wantsLayer = true
        field.frame.origin = .zero
        field.wantsLayer = true
        addSubview(field)
        veil.frame = bounds
        veil.imageScaling = .scaleNone
        veil.image = blurredImage(of: field)
        veil.wantsLayer = true
        addSubview(veil)
        field.layer?.opacity = 0
    }

    required init?(coder: NSCoder) { fatalError("unused") }

    func reveal(_ show: Bool) {
        fade(veil.layer, to: show ? 0 : 1)
        fade(field.layer, to: show ? 1 : 0)
    }

    private func fade(_ layer: CALayer?, to target: Float) {
        guard let layer = layer else { return }
        let animation = CABasicAnimation(keyPath: "opacity")
        animation.fromValue = layer.presentation()?.opacity ?? layer.opacity
        animation.toValue = target
        animation.duration = 0.18
        animation.timingFunction = CAMediaTimingFunction(name: .easeOut)
        layer.removeAnimation(forKey: "fade")
        layer.opacity = target
        layer.add(animation, forKey: "fade")
    }
}

// ToggleSwitch is a custom on/off control drawn in the app accent. NSSwitch
// cannot be tinted and renders grey inside menus (inactive window style).
final class ToggleSwitch: NSView {
    var isOn: Bool { didSet { render(animated: true) } }
    var onChanged: ((Bool) -> Void)?
    private let knob = CALayer()

    init(isOn: Bool) {
        self.isOn = isOn
        super.init(frame: NSRect(x: 0, y: 0, width: 40, height: 24))
        wantsLayer = true
        layer?.cornerRadius = 12
        knob.frame = CGRect(x: 2, y: 2, width: 20, height: 20)
        knob.cornerRadius = 10
        knob.backgroundColor = NSColor.white.cgColor
        knob.shadowColor = NSColor.black.cgColor
        knob.shadowOpacity = 0.18
        knob.shadowRadius = 1.5
        knob.shadowOffset = CGSize(width: 0, height: -0.5)
        layer?.addSublayer(knob)
        render(animated: false)
    }

    required init?(coder: NSCoder) { fatalError("unused") }

    private func render(animated: Bool) {
        CATransaction.begin()
        CATransaction.setDisableActions(!animated)
        CATransaction.setAnimationDuration(0.18)
        layer?.backgroundColor = (isOn ? accentColor : NSColor.systemGray.withAlphaComponent(0.35)).cgColor
        knob.frame.origin.x = isOn ? bounds.width - 22 : 2
        CATransaction.commit()
    }

    override func mouseDown(with event: NSEvent) {
        isOn.toggle()
        onChanged?(isOn)
    }
}

// ChipButton is one keep-awake choice: a pill that fills with the accent
// while it is the running choice.
final class ChipButton: NSView {
    var onClicked: (() -> Void)?
    let title: String
    let selected: Bool

    init(title: String, selected: Bool, frame: NSRect) {
        self.title = title
        self.selected = selected
        super.init(frame: frame)
        wantsLayer = true
        layer?.cornerRadius = frame.height / 2
        layer?.backgroundColor = (selected ? accentColor
            : (palette.dark ? NSColor.white.withAlphaComponent(0.08) : NSColor.black.withAlphaComponent(0.06))).cgColor
        let text = label(title, font: NSFont.systemFont(ofSize: 12, weight: .medium), color: selected ? .white : inkColor)
        text.alignment = .center
        let height = ceil(text.intrinsicContentSize.height)
        text.frame = NSRect(x: 2, y: (frame.height - height) / 2, width: frame.width - 4, height: height)
        addSubview(text)
        setAccessibilityRole(.button)
        setAccessibilityLabel(title)
    }

    required init?(coder: NSCoder) { fatalError("unused") }

    override func hitTest(_ point: NSPoint) -> NSView? { frame.contains(point) ? self : nil }

    override func mouseDown(with event: NSEvent) { onClicked?() }
}

// LoadGaugeView is one ring of the load card: the share as an arc that eases
// to each new reading, the number in the middle, a name and a detail below.
// Layer animations, since AppKit's animator() stalls in the menu's run loop.
final class LoadGaugeView: NSView {
    static let ring: CGFloat = 50
    static let height: CGFloat = ring + 6 + 15 + 14
    let kind: String
    private let track = CAShapeLayer()
    private let arc = CAShapeLayer()
    private let valueField: NSTextField
    private let detailField: NSTextField
    private(set) var value: Int?
    var valueText: String { valueField.stringValue }
    var detailText: String { detailField.stringValue }
    var arcEnd: CGFloat { arc.strokeEnd }

    init(kind: String, title: String, width: CGFloat) {
        self.kind = kind
        valueField = label("", font: NSFont.monospacedDigitSystemFont(ofSize: 13, weight: .semibold), color: inkColor)
        detailField = label("", font: NSFont.systemFont(ofSize: 10.5), color: dimColor)
        super.init(frame: NSRect(x: 0, y: 0, width: width, height: LoadGaugeView.height))
        wantsLayer = true
        let size = LoadGaugeView.ring, lineWidth: CGFloat = 4.5
        let ringRect = CGRect(x: (width - size) / 2, y: LoadGaugeView.height - size, width: size, height: size)
        // From twelve o'clock, clockwise.
        let path = CGMutablePath()
        path.addArc(center: CGPoint(x: ringRect.midX, y: ringRect.midY), radius: (size - lineWidth) / 2,
            startAngle: .pi / 2, endAngle: .pi / 2 - 2 * .pi, clockwise: true)
        for shape in [track, arc] {
            shape.path = path
            shape.fillColor = NSColor.clear.cgColor
            shape.lineWidth = lineWidth
            shape.contentsScale = 2
            layer?.addSublayer(shape)
        }
        track.strokeColor = dimColor.withAlphaComponent(0.22).cgColor
        arc.lineCap = .round
        arc.strokeEnd = 0
        valueField.alignment = .center
        valueField.frame = NSRect(x: ringRect.minX, y: ringRect.midY - 9, width: size, height: 17)
        addSubview(valueField)
        let name = label(title, font: NSFont.systemFont(ofSize: 12, weight: .medium), color: inkColor)
        name.alignment = .center
        name.frame = NSRect(x: 0, y: ringRect.minY - 6 - 15, width: width, height: 15)
        addSubview(name)
        detailField.alignment = .center
        detailField.frame = NSRect(x: 0, y: 0, width: width, height: 14)
        addSubview(detailField)
        setAccessibilityElement(true)
        setAccessibilityRole(.levelIndicator)
        setAccessibilityLabel(title)
    }

    required init?(coder: NSCoder) { fatalError("unused") }

    func show(_ reading: Int?, detail: String, animated: Bool) {
        let v = reading.map { max(0, min(100, $0)) }
        let end = CGFloat(v ?? 0) / 100
        let color = (v.map(loadLevelColor) ?? dimColor.withAlphaComponent(0.4)).cgColor
        CATransaction.begin()
        CATransaction.setDisableActions(true)
        if animated && !NSWorkspace.shared.accessibilityDisplayShouldReduceMotion {
            let grow = CABasicAnimation(keyPath: "strokeEnd")
            grow.fromValue = arc.presentation()?.strokeEnd ?? arc.strokeEnd
            grow.toValue = end
            grow.duration = 0.6
            grow.timingFunction = CAMediaTimingFunction(controlPoints: 0.2, 0.8, 0.2, 1)
            arc.add(grow, forKey: "strokeEnd")
            let tint = CABasicAnimation(keyPath: "strokeColor")
            tint.fromValue = arc.presentation()?.strokeColor ?? arc.strokeColor
            tint.toValue = color
            tint.duration = 0.4
            arc.add(tint, forKey: "strokeColor")
        }
        arc.strokeEnd = end
        arc.strokeColor = color
        CATransaction.commit()
        value = v
        let text = NSMutableAttributedString(string: v.map(String.init) ?? "–", attributes: [
            .font: NSFont.monospacedDigitSystemFont(ofSize: 13, weight: .semibold), .foregroundColor: inkColor,
            .paragraphStyle: centeredParagraph])
        if v != nil {
            text.append(NSAttributedString(string: "%", attributes: [
                .font: NSFont.systemFont(ofSize: 9, weight: .medium), .foregroundColor: dimColor,
                .paragraphStyle: centeredParagraph]))
        }
        valueField.attributedStringValue = text
        detailField.stringValue = v == nil ? "No reading" : detail
        setAccessibilityValue(v.map { "\($0)%" } ?? "No reading")
    }
}

// FleetCellView is one reading in the menu's rows: the share, right
// aligned, over a thin bar in the load's colour.
final class FleetCellView: NSView {
    static let width: CGFloat = 46
    static let height: CGFloat = 24
    let kind: String
    private let valueField: NSTextField
    private let track = CALayer()
    private let fill = CALayer()
    private(set) var value: Int?
    var valueText: String { valueField.stringValue }
    var fillFraction: CGFloat { FleetCellView.width > 0 ? fill.frame.width / FleetCellView.width : 0 }

    init(kind: String) {
        self.kind = kind
        valueField = label("", font: NSFont.monospacedDigitSystemFont(ofSize: 13, weight: .semibold), color: inkColor)
        super.init(frame: NSRect(x: 0, y: 0, width: FleetCellView.width, height: FleetCellView.height))
        wantsLayer = true
        valueField.alignment = .right
        valueField.frame = NSRect(x: 0, y: 8, width: FleetCellView.width, height: 16)
        addSubview(valueField)
        track.frame = CGRect(x: 0, y: 1, width: FleetCellView.width, height: 4)
        track.cornerRadius = 2
        track.backgroundColor = dimColor.withAlphaComponent(0.22).cgColor
        layer?.addSublayer(track)
        fill.frame = CGRect(x: 0, y: 1, width: 0, height: 4)
        fill.cornerRadius = 2
        layer?.addSublayer(fill)
        setAccessibilityElement(true)
        setAccessibilityRole(.levelIndicator)
    }

    required init?(coder: NSCoder) { fatalError("unused") }

    func show(_ reading: Int?, animated: Bool) {
        let v = reading.map { max(0, min(100, $0)) }
        let width = FleetCellView.width * CGFloat(v ?? 0) / 100
        let color = (v.map(loadLevelColor) ?? dimColor.withAlphaComponent(0.4)).cgColor
        CATransaction.begin()
        CATransaction.setDisableActions(!animated || NSWorkspace.shared.accessibilityDisplayShouldReduceMotion)
        CATransaction.setAnimationDuration(0.6)
        CATransaction.setAnimationTimingFunction(CAMediaTimingFunction(controlPoints: 0.2, 0.8, 0.2, 1))
        fill.frame = CGRect(x: 0, y: 1, width: v == nil ? 0 : max(v! > 0 ? 2 : 0, width), height: 4)
        fill.backgroundColor = color
        CATransaction.commit()
        value = v
        let text = NSMutableAttributedString(string: v.map(String.init) ?? "–", attributes: [
            .font: NSFont.monospacedDigitSystemFont(ofSize: 13, weight: .semibold), .foregroundColor: inkColor])
        if v != nil {
            text.append(NSAttributedString(string: "%", attributes: [
                .font: NSFont.systemFont(ofSize: 9, weight: .medium), .foregroundColor: dimColor]))
        }
        let right = NSMutableParagraphStyle()
        right.alignment = .right
        text.addAttribute(.paragraphStyle, value: right, range: NSRange(location: 0, length: text.length))
        valueField.attributedStringValue = text
        setAccessibilityValue(v.map { "\($0)%" } ?? "No reading")
    }
}

// LimitButton opens an account's usage limit choices. It sits on the
// account's title line: shown while the row is hovered, and always while a
// limit is set, tinted by what the limit does.
final class LimitButton: NSView {
    var onClicked: (() -> Void)?
    let pinned: Bool   // a limit is set or its choices are open: always shown

    init(frame: NSRect, tint: NSColor, pinned: Bool, tip: String) {
        self.pinned = pinned
        super.init(frame: frame)
        let icon = NSImageView(frame: bounds)
        let config = NSImage.SymbolConfiguration(pointSize: 11, weight: .semibold)
        icon.image = (NSImage(systemSymbolName: "gauge.with.dots.needle.33percent", accessibilityDescription: nil)
            ?? NSImage(systemSymbolName: "gauge", accessibilityDescription: nil))?.withSymbolConfiguration(config)
        icon.contentTintColor = tint
        addSubview(icon)
        toolTip = tip
        alphaValue = pinned ? 1 : 0
        setAccessibilityElement(true)
        setAccessibilityRole(.button)
        setAccessibilityLabel("Usage limit")
    }

    required init?(coder: NSCoder) { fatalError("unused") }

    func setHovered(_ hovered: Bool) { alphaValue = pinned || hovered ? 1 : 0 }

    override func hitTest(_ point: NSPoint) -> NSView? { frame.contains(point) ? self : nil }

    override func mouseDown(with event: NSEvent) { onClicked?() }
}

// TapArea turns a group of labels into one clickable control.
final class TapArea: NSView {
    var onClicked: (() -> Void)?

    override func hitTest(_ point: NSPoint) -> NSView? { frame.contains(point) ? self : nil }

    override func mouseDown(with event: NSEvent) { onClicked?() }
}

// SpinnerButton shows an SF Symbol in a plain CALayer (so AppKit never
// resets its anchor point) and spins it around its center while an action
// runs.
final class SpinnerButton: NSView {
    var onClicked: (() -> Void)?
    private let iconLayer = CALayer()
    private var busy = false

    init(symbol: String, size: CGFloat, color: NSColor) {
        super.init(frame: NSRect(x: 0, y: 0, width: size, height: size))
        wantsLayer = true
        let config = NSImage.SymbolConfiguration(pointSize: size * 0.58, weight: .medium)
            .applying(NSImage.SymbolConfiguration(paletteColors: [color]))
        let symbolView = NSImageView(frame: bounds)
        symbolView.image = NSImage(systemSymbolName: symbol, accessibilityDescription: nil)?
            .withSymbolConfiguration(config)
        if let rep = renderBitmap(symbolView) {
            iconLayer.contents = rep.cgImage
        }
        iconLayer.contentsScale = 2
        iconLayer.contentsGravity = .resizeAspect
        iconLayer.frame = bounds
        layer?.addSublayer(iconLayer)
        toolTip = "Refresh usage"
    }

    required init?(coder: NSCoder) { fatalError("unused") }

    override func mouseDown(with event: NSEvent) {
        guard !busy else { return }
        onClicked?()
    }

    func setBusy(_ value: Bool) {
        busy = value
        #if SWITCHER_LAYOUT_TEST
        iconLayer.removeAnimation(forKey: "spin")
        #else
        if value && !NSWorkspace.shared.accessibilityDisplayShouldReduceMotion { spin() }
        else { iconLayer.removeAnimation(forKey: "spin") }
        #endif
    }

    func spin() {
        let rotation = CABasicAnimation(keyPath: "transform.rotation.z")
        rotation.fromValue = 0
        rotation.toValue = -2 * Double.pi
        rotation.duration = 0.8
        rotation.repeatCount = .infinity
        iconLayer.add(rotation, forKey: "spin")
    }
}

// UpdateProgressView is the install card: the release on its way, the step
// it is on and a bar that eases toward each report, with a soft shine
// running along the filled part while the work goes on. Layer animations
// are used because AppKit's animator() stalls in the menu's run loop.
final class UpdateProgressView: NSView {
    static let height: CGFloat = 66
    private let percent = label("", font: NSFont.monospacedDigitSystemFont(ofSize: 12, weight: .medium), color: dimColor)
    private let detail = label("", font: NSFont.systemFont(ofSize: 11), color: dimColor)
    private let track = CALayer()
    private let fill = CAGradientLayer()
    private let shine = CAGradientLayer()
    private(set) var progress: InstallProgress

    init(width: CGFloat, release: String?, progress: InstallProgress) {
        self.progress = progress
        super.init(frame: NSRect(x: 0, y: 0, width: width, height: Self.height))
        wantsLayer = true
        layer?.backgroundColor = surfaceColor.cgColor
        layer?.borderColor = cardBorderColor.cgColor
        layer?.borderWidth = 1
        layer?.cornerRadius = 10
        let inner = width - 2 * cardInset
        let titleText = release.map { "Updating to \($0)" } ?? "Updating Switcher"
        let title = label(titleText, font: NSFont.systemFont(ofSize: 12.5, weight: .semibold), color: inkColor)
        title.frame = NSRect(x: cardInset, y: 40, width: inner - 52, height: 16)
        addSubview(title)
        percent.alignment = .right
        percent.frame = NSRect(x: width - cardInset - 48, y: 40, width: 48, height: 16)
        addSubview(percent)

        track.frame = CGRect(x: cardInset, y: 29, width: inner, height: 6)
        track.cornerRadius = 3
        track.masksToBounds = true
        track.backgroundColor = (palette.dark ? NSColor.white.withAlphaComponent(0.1)
            : NSColor.black.withAlphaComponent(0.07)).cgColor
        layer?.addSublayer(track)
        fill.frame = CGRect(x: 0, y: 0, width: track.bounds.height, height: track.bounds.height)
        fill.cornerRadius = 3
        fill.masksToBounds = true
        fill.startPoint = CGPoint(x: 0, y: 0.5)
        fill.endPoint = CGPoint(x: 1, y: 0.5)
        fill.colors = [accentColor.blended(withFraction: 0.12, of: .black) ?? accentColor,
            accentColor.blended(withFraction: 0.22, of: .white) ?? accentColor].map(\.cgColor)
        track.addSublayer(fill)
        shine.frame = CGRect(x: -56, y: 0, width: 56, height: track.bounds.height)
        shine.startPoint = CGPoint(x: 0, y: 0.5)
        shine.endPoint = CGPoint(x: 1, y: 0.5)
        shine.colors = [0, 0.5, 0].map { NSColor.white.withAlphaComponent($0).cgColor }
        fill.addSublayer(shine)

        detail.frame = NSRect(x: cardInset, y: 9, width: inner, height: 14)
        addSubview(detail)
        setAccessibilityElement(true)
        setAccessibilityRole(.progressIndicator)
        setAccessibilityLabel(titleText)
        show(progress, animated: false)
        #if !SWITCHER_LAYOUT_TEST
        if !NSWorkspace.shared.accessibilityDisplayShouldReduceMotion { startShine() }
        #endif
    }

    required init?(coder: NSCoder) { fatalError("unused") }

    var fillWidth: CGFloat { fill.frame.width }
    var percentText: String { percent.stringValue }
    var detailText: String { detail.stringValue }

    func show(_ progress: InstallProgress, animated: Bool = true) {
        self.progress = progress
        let fraction = min(max(progress.fraction, 0), 1)
        percent.stringValue = "\(Int((fraction * 100).rounded()))%"
        detail.stringValue = installStepText(progress)
        detail.toolTip = detail.stringValue
        setAccessibilityValue(detail.stringValue + ", \(percent.stringValue)")
        CATransaction.begin()
        CATransaction.setDisableActions(!animated)
        CATransaction.setAnimationDuration(0.45)
        CATransaction.setAnimationTimingFunction(CAMediaTimingFunction(name: .easeOut))
        fill.frame.size.width = max(track.bounds.height, track.bounds.width * CGFloat(fraction))
        CATransaction.commit()
    }

    // The shine crosses the whole track; the fill clips it, so it only
    // shows on the part already done and rests a beat before the next pass.
    private func startShine() {
        let run = CABasicAnimation(keyPath: "position.x")
        run.fromValue = -shine.bounds.width / 2
        run.toValue = track.bounds.width + shine.bounds.width / 2
        run.duration = 1.8
        run.repeatCount = .infinity
        run.timingFunction = CAMediaTimingFunction(name: .easeInEaseOut)
        shine.add(run, forKey: "shine")
    }
}

struct OwnedServer {
    let id: UUID
    let terminate: () -> Void
}

private func onMain(_ action: @escaping () -> Void) {
    if Thread.isMainThread { action() } else { DispatchQueue.main.async(execute: action) }
}

private func fixtureRuntimeError() -> NSError {
    NSError(domain: "SwitcherFixture", code: 1,
        userInfo: [NSLocalizedDescriptionKey: "Runtime actions disabled in fixtures"])
}

// Only these adapters reach HTTP, private files, processes, or modal UI.
// Layout fixtures start with inert adapters and opt into synthetic ones.
struct MenuRuntime {
    var request: (URLRequest, @escaping (Data?, URLResponse?, Error?) -> Void) -> Void = { request, completion in
        #if SWITCHER_LAYOUT_TEST
        completion(nil, nil, fixtureRuntimeError())
        #else
        let configuration = URLSessionConfiguration.ephemeral
        configuration.timeoutIntervalForRequest = request.timeoutInterval
        configuration.timeoutIntervalForResource = request.timeoutInterval
        configuration.httpCookieStorage = nil
        configuration.urlCache = nil
        let session = URLSession(configuration: configuration)
        session.dataTask(with: request) { data, response, error in
            completion(data, response, error)
            session.finishTasksAndInvalidate()
        }.resume()
        #endif
    }
    var deviceToken: () -> String? = currentDeviceToken
    var alertsEnabled: () -> Bool = resetAlertsEnabledOnDisk
    var loadLedger: () throws -> ResetAlertLedger = {
        #if SWITCHER_LAYOUT_TEST
        return ResetAlertLedger(alerts: [], deliveredIDs: [])
        #else
        return try loadResetAlertLedger(at: URL(fileURLWithPath: NSHomeDirectory() + "/.switcher/reset-alerts.json"))
        #endif
    }
    var saveLedger: (ResetAlertLedger) throws -> Void = { ledger in
        #if !SWITCHER_LAYOUT_TEST
        try saveResetAlertLedger(ledger, at: URL(fileURLWithPath: NSHomeDirectory() + "/.switcher/reset-alerts.json"))
        #endif
    }
    var schedule: (TimeInterval, @escaping () -> Void) -> Void = { delay, task in
        #if !SWITCHER_LAYOUT_TEST
        DispatchQueue.main.asyncAfter(deadline: .now() + delay, execute: task)
        #endif
    }
    var launchServer: (@escaping (UUID) -> Void) throws -> OwnedServer = { exited in
        #if SWITCHER_LAYOUT_TEST
        throw fixtureRuntimeError()
        #else
        let server = URL(fileURLWithPath: Bundle.main.bundlePath + "/Contents/MacOS/SwitcherServer")
        let logDir = NSHomeDirectory() + "/.switcher"
        try FileManager.default.createDirectory(atPath: logDir, withIntermediateDirectories: true,
                                                attributes: [.posixPermissions: 0o700])
        let logPath = logDir + "/server.log"
        if !FileManager.default.fileExists(atPath: logPath) {
            FileManager.default.createFile(atPath: logPath, contents: nil, attributes: [.posixPermissions: 0o600])
        }
        try FileManager.default.setAttributes([.posixPermissions: 0o600], ofItemAtPath: logPath)
        let process = Process(), id = UUID()
        process.executableURL = server
        process.arguments = ["--port", "8787"]
        if let handle = FileHandle(forWritingAtPath: logPath) {
            handle.seekToEndOfFile()
            process.standardOutput = handle
            process.standardError = handle
        }
        process.terminationHandler = { _ in onMain { exited(id) } }
        try process.run()
        return OwnedServer(id: id, terminate: { if process.isRunning { process.terminate() } })
        #endif
    }
    var showError: (String, String) -> Void = { title, detail in
        #if !SWITCHER_LAYOUT_TEST
        let alert = NSAlert()
        alert.messageText = title
        alert.informativeText = detail
        alert.addButton(withTitle: "OK")
        alert.runModal()
        #endif
    }
    var confirmHostUpdate: (_ host: String, _ release: String) -> Bool = { host, release in
        #if SWITCHER_LAYOUT_TEST
        return true
        #else
        NSApp.activate(ignoringOtherApps: true)
        return hostUpdateConfirmation(host: host, release: release).runModal() == .alertSecondButtonReturn
        #endif
    }
    var confirmHandBack: (_ on: Bool, _ host: String?) -> Bool = { on, host in
        #if SWITCHER_LAYOUT_TEST
        return true
        #else
        NSApp.activate(ignoringOtherApps: true)
        return handBackConfirmation(on: on, host: host).runModal() == .alertSecondButtonReturn
        #endif
    }
    var terminateApplication: () -> Void = {
        #if !SWITCHER_LAYOUT_TEST
        NSApp.terminate(nil)
        #endif
    }
    // The version this app was launched as, and the version of the app now
    // on disk. They differ once an update replaced Switcher.app.
    var launchedAppVersion: () -> String? = {
        #if SWITCHER_LAYOUT_TEST
        return nil
        #else
        guard Bundle.main.bundlePath.hasSuffix(".app") else { return nil }
        return Bundle.main.object(forInfoDictionaryKey: "CFBundleShortVersionString") as? String
        #endif
    }
    var diskAppVersion: () -> String? = {
        #if SWITCHER_LAYOUT_TEST
        return nil
        #else
        let url = URL(fileURLWithPath: Bundle.main.bundlePath + "/Contents/Info.plist")
        guard let data = try? Data(contentsOf: url),
              let plist = try? PropertyListSerialization.propertyList(from: data, format: nil) as? [String: Any] else { return nil }
        return plist["CFBundleShortVersionString"] as? String
        #endif
    }
    // Small per-Mac menu preferences, such as a closed section.
    var loadFlag: (String) -> Bool = { key in
        #if SWITCHER_LAYOUT_TEST
        return false
        #else
        return UserDefaults.standard.bool(forKey: key)
        #endif
    }
    var saveFlag: (String, Bool) -> Void = { key, value in
        #if !SWITCHER_LAYOUT_TEST
        UserDefaults.standard.set(value, forKey: key)
        #endif
    }
    // relaunchApp opens the app again once this process has exited.
    var relaunchApp: () -> Void = {
        #if !SWITCHER_LAYOUT_TEST
        let process = Process()
        process.executableURL = URL(fileURLWithPath: "/bin/sh")
        process.arguments = ["-c", "while kill -0 \"$1\" 2>/dev/null; do sleep 0.2; done; exec /usr/bin/open \"$0\"",
            Bundle.main.bundlePath, String(ProcessInfo.processInfo.processIdentifier)]
        try? process.run()
        #endif
    }
}

func menuHTTPResult(_ data: Data?, response: URLResponse?, error: Error?) -> Result<Data, Error> {
    if let error = error {
        let failure = error as NSError
        if failure.domain == NSURLErrorDomain, failure.code == URLError.timedOut.rawValue {
            return .failure(NSError(domain: NSURLErrorDomain, code: failure.code,
                userInfo: [NSLocalizedDescriptionKey: "Switcher request timed out. Try again."]))
        }
        return .failure(error)
    }
    guard let response = response as? HTTPURLResponse else {
        return .failure(NSError(domain: "SwitcherHTTP", code: 0,
            userInfo: [NSLocalizedDescriptionKey: "Could not reach Switcher"]))
    }
    guard (200..<300).contains(response.statusCode) else {
        let body = data.flatMap { try? JSONSerialization.jsonObject(with: $0) as? [String: Any] }
        let message = body?["error"] as? String ?? (body?["error"] as? [String: Any])?["message"] as? String
        let backup = body?["backup"] as? String ?? (body?["result"] as? [String: Any])?["backup"] as? String
        let detail = [message, body?["details"] as? String, backup.flatMap { $0.isEmpty ? nil : "Backup: " + $0 }]
            .compactMap { $0 }.joined(separator: "\n")
        return .failure(NSError(domain: "SwitcherHTTP", code: response.statusCode,
            userInfo: [NSLocalizedDescriptionKey: detail.isEmpty ? "Switcher returned HTTP \(response.statusCode)" : detail]))
    }
    return .success(data ?? Data())
}

// badgedStatusImage puts the update badge on the menu bar mark: a disc at
// the lower right with an up arrow cut out of it, set apart from the mark
// by a thin gap. The image grows a little to the right, so the badge
// covers less of the S. Everything stays one template image, so macOS
// tints the badge with the mark for a light or dark menu bar.
func badgedStatusImage(_ mark: NSImage) -> NSImage {
    let size = NSSize(width: mark.size.width + mark.size.height * 0.3, height: mark.size.height)
    let image = NSImage(size: size, flipped: false) { rect in
        guard let context = NSGraphicsContext.current?.cgContext else { return false }
        mark.draw(in: NSRect(origin: .zero, size: mark.size))
        let radius = rect.height * 0.25
        let center = CGPoint(x: rect.maxX - radius, y: rect.minY + radius)
        func disc(_ r: CGFloat) -> CGRect { CGRect(x: center.x - r, y: center.y - r, width: 2 * r, height: 2 * r) }
        context.setBlendMode(.clear)
        context.fillEllipse(in: disc(radius + rect.height * 0.07))
        context.setBlendMode(.normal)
        context.setFillColor(NSColor.black.cgColor)
        context.fillEllipse(in: disc(radius))
        let arm = radius * 0.5, rise = radius * 0.55
        context.move(to: CGPoint(x: center.x, y: center.y - rise))
        context.addLine(to: CGPoint(x: center.x, y: center.y + rise))
        context.move(to: CGPoint(x: center.x - arm, y: center.y + rise - arm))
        context.addLine(to: CGPoint(x: center.x, y: center.y + rise))
        context.addLine(to: CGPoint(x: center.x + arm, y: center.y + rise - arm))
        context.setBlendMode(.clear)
        context.setLineWidth(rect.height * 0.08)
        context.setLineCap(.round)
        context.setLineJoin(.round)
        context.strokePath()
        return true
    }
    image.isTemplate = true
    return image
}

let awakeCollapsedKey = "keepAwakeCollapsed"

final class AppDelegate: NSObject, NSApplicationDelegate, NSMenuDelegate, UNUserNotificationCenterDelegate {
    #if SWITCHER_LAYOUT_TEST
    let statusItem: NSStatusItem? = nil
    #else
    let statusItem: NSStatusItem? = NSStatusBar.system.statusItem(withLength: NSStatusItem.variableLength)
    #endif
    let menu = NSMenu()
    let runtime: MenuRuntime
    var serverProcess: OwnedServer?
    var cachedState: AppState? { didSet { refreshStatusIcon() } }
    var hoverCards: [HoverCard] = []
    // The load card, lit on hover like the account cards.
    var loadHover: HoverCard?
    var hoverTimer: Timer?
    var menuOpen = false
    private var stateRequest = 0
    private var providerItems: [String: NSMenuItem] = [:]
    private var providerHovers: [String: HoverCard] = [:]
    private var countdownLabels: [(NSTextField, Double)] = []
    private var nextExhaustionChange = Date.distantFuture
    private var claudeSyncPhase = "idle"
    private var claudeSyncDetail = ""
    private var claudeSyncGeneration = 0
    private var claudeSyncConfirming = false
    private var switchingAccountID: String?
    private var nativeSwitchMessage = ""
    private var resetAlerts: [ResetAlert] = []
    private var deliveredResetIDs = Set<String>()
    private var sendingResetIDs = Set<String>()
    private var permissionRequested = false
    private var notificationPermission: ResetAlertPermission?
    private var savedResetLedger: ResetAlertLedger?
    private var serverStarting = false
    private var quitting = false
    private var recoveryGeneration = 0
    private var recoveryAttempts = 0
    private var stableRecoveryGeneration: Int?
    private var usageRefreshRunning = false
    private var refreshButton: SpinnerButton?
    private var updateActionRunning = false
    private var hostUpdateRunning = false   // this Mac asked its host to update
    private var updateGeneration = 0
    private(set) var installProgress: InstallProgress?   // set while an install runs
    private var installRelease: String?
    private(set) var installProgressView: UpdateProgressView?
    private var menuActionMessage = ""     // stays until the next action
    private var menuNote = ""              // a success note, gone when the menu closes
    private(set) var updateCheckNote: String?  // shown in the update button until the menu closes
    private var awakeBusy = false
    private(set) var systemLoad: SystemLoad?           // the last load reading
    private(set) var loadGauges: [String: LoadGaugeView] = [:]
    private var loadShape: String?                      // the shape of the card on screen
    private var loadTimer: Timer?
    private var loadRequest = 0
    private(set) var loadInFlight = false                // a reading is on its way; ticks wait for it
    private(set) var systemFleet: LoadFleet?            // every computer's load, and which the menu shows
    private var fleetMissingUntil: Date?                // an older server without it: asked again after this
    private(set) var fleetGauges: [String: LoadGaugeView] = [:]   // by "id|kind", or "peak|kind"
    private(set) var fleetCells: [String: FleetCellView] = [:]    // the rows' readings, by "id|kind"
    private var fleetNotes: [String: NSTextField] = [:]          // why a computer has no reading, by id
    private var fleetHovers: [HoverCard] = []
    private var fleetShape: String?
    private(set) var limitEditingID: String?            // the account whose limit choices are open
    private var limitSaving = false
    private var awakeChoice: String?        // the chip that started the running session
    private var awakeShowingTimes = false   // "Until…" shows clock times instead of durations
    private var awakeOptionsOpen = false
    private(set) var awakeCollapsed = false
    private var awakeStatusLabel: NSTextField?
    private var awakeSummaryLabel: NSTextField?
    private var relaunching = false
    private var terminationSignal: DispatchSourceSignal?
    private var statusMark: NSImage?
    private(set) var statusBadge: String?   // the release the menu bar badge announces
    private(set) var liveEtag = ""          // the state's tag the menu saw last
    private var liveGeneration = 0
    private var liveFailures = 0

    init(runtime: MenuRuntime = MenuRuntime()) {
        self.runtime = runtime
        super.init()
        awakeCollapsed = runtime.loadFlag(awakeCollapsedKey)
    }

    var resetAlertLedger: ResetAlertLedger {
        ResetAlertLedger(alerts: resetAlerts, deliveredIDs: deliveredResetIDs.sorted())
    }

    func restoreResetLedger(_ ledger: ResetAlertLedger) {
        resetAlerts = ledger.alerts
        deliveredResetIDs = Set(ledger.deliveredIDs)
        savedResetLedger = ledger
    }

    private func persistResetAlerts() {
        let ledger = ResetAlertLedger(alerts: resetAlerts, deliveredIDs: deliveredResetIDs.sorted())
        guard ledger != savedResetLedger else { return }
        do {
            try runtime.saveLedger(ledger)
            savedResetLedger = ledger
        } catch {
            NSLog("Switcher could not save reset alerts: %@", error.localizedDescription)
        }
    }

    private func clearResetAlerts() {
        if !resetAlerts.isEmpty || !deliveredResetIDs.isEmpty || !sendingResetIDs.isEmpty {
            resetAlerts = []
            deliveredResetIDs.removeAll()
            sendingResetIDs.removeAll()
            persistResetAlerts()
        }
    }

    func userNotificationCenter(_ center: UNUserNotificationCenter, willPresent notification: UNNotification,
                                withCompletionHandler completionHandler: @escaping (UNNotificationPresentationOptions) -> Void) {
        completionHandler([.banner, .sound])
    }

    func applicationDidFinishLaunching(_ notification: Notification) {
        #if !SWITCHER_LAYOUT_TEST
        UNUserNotificationCenter.current().delegate = self
        // The updater stops the app with SIGTERM before opening the new one.
        // Quit properly, so the owned server stops and restores sleep.
        signal(SIGTERM, SIG_IGN)
        let termination = DispatchSource.makeSignalSource(signal: SIGTERM, queue: .main)
        termination.setEventHandler { [weak self] in self?.quit() }
        termination.resume()
        terminationSignal = termination
        ensureServerRunning()
        do {
            restoreResetLedger(try runtime.loadLedger())
        } catch {
            NSLog("Switcher could not load reset alerts: %@", error.localizedDescription)
        }
        // The Switcher mark as a template image, so macOS tints it for the
        // menu bar's appearance.
        if let mark = Bundle.main.image(forResource: "MenubarTemplate") {
            mark.isTemplate = true
            mark.size = NSSize(width: 18, height: 18)
            statusMark = mark
            statusItem?.button?.image = mark
        } else {
            statusItem?.button?.title = "⇄"
        }
        // No tooltip on the mark: one that comes up as the menu opens is
        // drawn where the pointer has moved to, inside the menu, and the
        // menu's tracking keeps it from being taken down, so it stays on the
        // screen after the menu closes. VoiceOver reads the label instead.
        statusItem?.button?.setAccessibilityLabel("Switcher")
        refreshStatusIcon()
        menu.autoenablesItems = false
        statusItem?.menu = menu
        menu.delegate = self
        rebuildMenu()
        fetchStateAsync()
        fetchLoadAsync()
        watchStateChanges()
        // A wait that was open while the Mac slept may hang on a dead
        // connection; start a fresh one.
        _ = NSWorkspace.shared.notificationCenter.addObserver(forName: NSWorkspace.didWakeNotification,
            object: nil, queue: .main) { [weak self] _ in self?.watchStateChanges() }
        // Keep the cache warm so the menu opens instantly with recent data;
        // also the fallback while the server cannot say when it changed.
        let warm = Timer(timeInterval: 60, repeats: true) { [weak self] _ in self?.fetchStateAsync() }
        RunLoop.main.add(warm, forMode: .common)
        let alerts = Timer(timeInterval: 15, repeats: true) { [weak self] _ in self?.deliverDueResetAlerts() }
        RunLoop.main.add(alerts, forMode: .common)
        #endif
    }

    // The menu bar mark carries a badge while a newer release waits.
    func refreshStatusIcon() {
        let update = cachedState?.update
        let badge = update?.update_available == true ? (update?.latest ?? "") : nil
        guard badge != statusBadge else { return }
        statusBadge = badge
        guard let button = statusItem?.button else { return }
        button.setAccessibilityLabel(badge.map { $0.isEmpty ? "Switcher, update available" : "Switcher, \($0) available" } ?? "Switcher")
        guard let mark = statusMark else { return }
        let image = badge == nil ? mark : badgedStatusImage(mark)
        image.accessibilityDescription = badge == nil ? "Switcher" : "Switcher, update available"
        button.image = image
    }

    // Opening draws from the cache immediately (no network on the main
    // thread), then refreshes in the background and patches the menu only if
    // the data changed. A poll drives hover while open.
    func menuWillOpen(_ menu: NSMenu) {
        menuOpen = true
        prepareMenuForOpening()
        fetchStateAsync()
        hoverTimer?.invalidate()
        let timer = Timer(timeInterval: 0.05, repeats: true) { [weak self] _ in self?.pollHover() }
        RunLoop.main.add(timer, forMode: .common)
        hoverTimer = timer
        // The load card reads only while someone looks.
        fetchLoadAsync()
        loadTimer?.invalidate()
        let load = Timer(timeInterval: 2, repeats: true) { [weak self] _ in self?.fetchLoadAsync() }
        RunLoop.main.add(load, forMode: .common)
        loadTimer = load
    }

    // The menu is built ahead of the click. Only time-sensitive labels need
    // attention here; expensive image rendering stays off the opening path.
    func prepareMenuForOpening(now: Date = Date()) {
        if menu.items.isEmpty || palette.dark != Palette.current().dark || now >= nextExhaustionChange {
            rebuildMenu()
            return
        }
        for (label, reset) in countdownLabels {
            guard let remaining = resetRemaining(reset) else { label.isHidden = true; continue }
            let text = "↻ " + remaining
            if textWidth(text, font: label.font!) > label.frame.width {
                rebuildMenu()
                return
            }
            label.isHidden = false
            label.stringValue = text
            label.toolTip = exactResetTime(reset)
        }
        refreshAwakeStatus()
    }

    // Compare only the data the menu actually decodes. Health timestamps and
    // other web-only API fields cannot force a menu rebuild.
    func applyMenuState(_ received: AppState) {
        let state = received.withoutInactive()
        let previous = cachedState
        cachedState = state
        if menuActionMessage == "Switcher server stopped" || menuActionMessage == "Could not start Switcher server" {
            menuActionMessage = ""
        }
        if Date() >= nextExhaustionChange { rebuildMenu(); return }
        guard previous != state else { return }
        guard let previous = previous, previous.order == state.order, previous.hidden == state.hidden,
              previous.version == state.version, previous.update == state.update,
              previous.menu_usage_bars == state.menu_usage_bars,
              previous.reset_notifications == state.reset_notifications,
              previous.awake == state.awake,
              previous.remote == state.remote, previous.handed_back == state.handed_back,
              palette.dark == Palette.current().dark else { rebuildMenu(); return }
        let oldProviders = Set(previous.accounts.map(\.provider))
        let newProviders = Set(state.accounts.map(\.provider))
        guard oldProviders == newProviders else { rebuildMenu(); return }
        for providerID in providerItems.keys {
            let accounts = state.accounts.filter { $0.provider == providerID }
            if accounts == previous.accounts.filter({ $0.provider == providerID }) { continue }
            let card = providerCard(providerID: providerID, accounts: accounts,
                contentWidth: menuWidth - 2 * edgeInset, showUsageBars: state.menu_usage_bars ?? true)
            providerItems[providerID]?.view = centered(card)
            providerHovers[providerID] = card as? HoverCard
        }
        hoverCards = Array(providerHovers.values) + [loadHover].compactMap { $0 } + fleetHovers
        // Discard references to labels in replaced provider cards.
        countdownLabels.removeAll { label, _ in
            !providerHovers.values.contains { label.isDescendant(of: $0) }
        }
        updateExhaustionDeadline()
    }

    private func updateExhaustionDeadline() {
        let now = Date()
        nextExhaustionChange = (cachedState?.accounts ?? []).compactMap { $0.exhausted_until }
            .map { Date(timeIntervalSince1970: $0) }.filter { $0 > now }.min() ?? .distantFuture
    }

    func applyNotificationPermission(_ permission: ResetAlertPermission) {
        guard notificationPermission != permission else { return }
        notificationPermission = permission
        // The prepared menu must be ready on the next click, even when the
        // permission result arrived while it was closed.
        rebuildMenu()
    }

    func menuDidClose(_ menu: NSMenu) {
        menuOpen = false
        hoverTimer?.invalidate()
        hoverTimer = nil
        loadTimer?.invalidate()
        loadTimer = nil
        hoverCards.forEach { $0.clearHover() }
        // The menu opens on durations again, not on a half-made time choice,
        // and without the notes of the last visit or open limit choices.
        if awakeShowingTimes || !menuNote.isEmpty || updateCheckNote != nil || limitEditingID != nil {
            awakeShowingTimes = false
            limitEditingID = nil
            menuNote = ""
            updateCheckNote = nil
            rebuildMenu()
        }
    }

    func pollHover() {
        let point = NSEvent.mouseLocation
        hoverCards.forEach { $0.updateHover(screenPoint: point) }
        refreshAwakeStatus()
    }

    // The keep-awake countdown changes without new server data.
    private func refreshAwakeStatus() {
        guard let awake = cachedState?.awake else { return }
        if let label = awakeStatusLabel {
            let text = awakeStatusText(awake)
            if label.stringValue != text { label.stringValue = text }
        }
        if let label = awakeSummaryLabel {
            let text = awakeSummary(awake).text
            if label.stringValue != text { label.stringValue = text }
        }
    }

    // fetchStateAsync refreshes the cache off the main thread. The menu is
    // rebuilt only when the JSON differs from what is currently shown.
    func beginStateRequest() -> Int {
        stateRequest += 1
        return stateRequest
    }

    @discardableResult
    func acceptStateResponse(_ state: AppState, serial: Int) -> Bool {
        guard serial == stateRequest, !quitting else { return false }
        applyMenuState(state)
        if serverProcess != nil, recoveryAttempts > 0, stableRecoveryGeneration != recoveryGeneration {
            let generation = recoveryGeneration
            stableRecoveryGeneration = generation
            runtime.schedule(60) { [weak self] in
                guard let self = self, !self.quitting, self.serverProcess != nil,
                      self.cachedState != nil, self.recoveryGeneration == generation else { return }
                self.recoveryAttempts = 0
            }
        }
        return true
    }

    private func performRequest(_ request: URLRequest, completion: @escaping (Data?, URLResponse?, Error?) -> Void) {
        runtime.request(request) { data, response, error in
            onMain { completion(data, response, error) }
        }
    }

    private func makeRequest(path: String, method: String = "GET", body: [String: Any]? = nil,
                             timeout: TimeInterval = 5) -> URLRequest {
        var request = URLRequest(url: hubURL.appendingPathComponent(path))
        request.httpMethod = method
        request.timeoutInterval = timeout
        if let body = body, let data = try? JSONSerialization.data(withJSONObject: body) {
            request.httpBody = data
            request.setValue("application/json", forHTTPHeaderField: "Content-Type")
        }
        if let token = runtime.deviceToken() { signRequest(&request, token: token) }
        return request
    }

    func fetchStateAsync() {
        guard !quitting else { return }
        let serial = beginStateRequest()
        let request = makeRequest(path: "api/state")
        performRequest(request) { [weak self] data, response, _ in
            guard let self = self, !self.quitting, serial == self.stateRequest else { return }
            if (response as? HTTPURLResponse)?.statusCode == 401,
               !signedBy(request, self.runtime.deviceToken()) {
                self.fetchStateAsync()
                return
            }
            guard let data = data,
                  (response as? HTTPURLResponse)?.statusCode == 200,
                  let decoded = try? JSONDecoder().decode(AppState.self, from: data) else {
                self.cachedState = nil
                self.rebuildMenu()
                return
            }
            guard self.acceptStateResponse(decoded, serial: serial) else { return }
            if self.menuOpen { self.prepareMenuForOpening() }
            self.updateResetAlerts()
            self.relaunchIfReplaced()
        }
    }

    // fetchLoadAsync takes a load reading off the main thread: this Mac's,
    // or the host's while its accounts are used. One at a time: a tick while
    // a reading is on its way waits for it, so a slow answer, such as a host
    // that does not reply, still arrives and is shown. An older server has
    // no readings (404) and shows no card.
    //
    // It reads every computer's load, the ones chosen in Settings drawn in
    // their layout; a server without that (404) gives this Mac's or the
    // host's alone, and is asked again after a while.
    func fetchLoadAsync() {
        guard !quitting, !loadInFlight else { return }
        loadInFlight = true
        loadRequest += 1
        let serial = loadRequest
        let fleet = fleetMissingUntil.map { Date() >= $0 } ?? true
        performRequest(makeRequest(path: fleet ? "api/system/fleet" : "api/system", timeout: 8)) { [weak self] data, response, _ in
            guard let self = self else { return }
            if serial == self.loadRequest { self.loadInFlight = false }
            guard !self.quitting, serial == self.loadRequest else { return }
            let status = (response as? HTTPURLResponse)?.statusCode
            if fleet {
                if status == 404 {
                    self.fleetMissingUntil = Date().addingTimeInterval(600)
                    if self.systemFleet != nil {
                        self.systemFleet = nil
                        self.rebuildMenu()
                    }
                    self.fetchLoadAsync()
                    return
                }
                guard status == 200, let data = data,
                      let answer = try? JSONDecoder().decode(LoadFleet.self, from: data) else { return }
                self.fleetMissingUntil = nil
                self.applyFleet(answer)
                return
            }
            if status == 404, self.systemLoad != nil || self.systemFleet != nil {
                self.systemLoad = nil
                self.systemFleet = nil
                self.rebuildMenu()
                return
            }
            guard status == 200, let data = data,
                  let load = try? JSONDecoder().decode(SystemLoad.self, from: data) else { return }
            self.applyLoad(load)
        }
    }

    // applyLoad moves the rings to a new reading, and draws the card anew
    // only when it changes shape (another computer, a reading gone or back).
    func applyLoad(_ load: SystemLoad) {
        let previous = systemLoad
        systemLoad = load
        if systemFleet != nil {
            systemFleet = nil
            if cachedState != nil { rebuildMenu() }
            return
        }
        guard previous != load, cachedState != nil else { return }
        if load.shape == loadShape, !load.available || !loadGauges.isEmpty {
            for (kind, gauge) in loadGauges {
                gauge.show(load.value(kind), detail: loadDetail(kind, load), animated: true)
            }
            return
        }
        rebuildMenu()
    }

    // watchStateChanges waits, off the main thread, for Switcher to say its
    // state changed, then reads it: a switch made on another computer or by
    // automatic switching reaches the cache at once, and an open menu
    // patches itself. Each answer starts the next wait. An older server
    // answers 404 and is asked again after a while, in case it was updated;
    // errors back off. The timers above carry on either way.
    func watchStateChanges() {
        guard !quitting else { return }
        liveGeneration += 1
        let generation = liveGeneration
        var request = makeRequest(path: "api/state/changes", timeout: 35)
        if let url = request.url, var components = URLComponents(url: url, resolvingAgainstBaseURL: false) {
            components.queryItems = [URLQueryItem(name: "since", value: liveEtag)]
            request.url = components.url
            // Signed again: the proof covers the query.
            if let token = runtime.deviceToken() { signRequest(&request, token: token) }
        }
        performRequest(request) { [weak self] data, response, _ in
            guard let self = self, !self.quitting, generation == self.liveGeneration else { return }
            let status = (response as? HTTPURLResponse)?.statusCode
            if status == 200, let data = data, let answer = try? JSONDecoder().decode(StateChanges.self, from: data) {
                self.liveFailures = 0
                self.liveEtag = answer.etag
                if answer.changed { self.fetchStateAsync() }
                self.watchStateChanges()
                return
            }
            var delay: TimeInterval = 300
            if status != 404 {
                self.liveFailures += 1
                delay = min(pow(2, Double(self.liveFailures - 1)), 30)
            }
            self.runtime.schedule(delay) { [weak self] in
                guard let self = self, generation == self.liveGeneration else { return }
                self.watchStateChanges()
            }
        }
    }

    // Persist upcoming and recently due windows. Nothing is pre-queued in
    // macOS, so disabling alerts still takes effect before delivery.
    func updateResetAlerts() {
        guard let state = cachedState else { return }
        if state.reset_notifications != true {
            clearResetAlerts()
            return
        }
        let now = Date()
        resetAlerts = reconciledResetAlerts(resetAlerts, state: state, now: now)
        deliveredResetIDs.formIntersection(Set(resetAlerts.map(\.id)))
        persistResetAlerts()
        #if !SWITCHER_LAYOUT_TEST
        let center = UNUserNotificationCenter.current()
        center.getNotificationSettings { [weak self] settings in
            DispatchQueue.main.async {
                guard let self = self else { return }
                let permission = resetAlertPermission(settings)
                self.applyNotificationPermission(permission)
                guard settings.authorizationStatus == .notDetermined,
                      self.cachedState?.reset_notifications == true, !self.permissionRequested else { return }
                self.permissionRequested = true
                center.requestAuthorization(options: [.alert, .sound]) { [weak self] _, _ in
                    center.getNotificationSettings { result in
                        DispatchQueue.main.async {
                            self?.applyNotificationPermission(resetAlertPermission(result))
                        }
                    }
                }
            }
        }
        #endif
    }

    func deliverDueResetAlerts() {
        guard let cachedState = cachedState else { return }
        guard cachedState.reset_notifications == true, runtime.alertsEnabled() else {
            clearResetAlerts()
            return
        }
        // The state poll refreshes this permission every minute. Do not
        // hammer the server for a due alert while macOS blocks banners.
        guard notificationPermission?.canSend == true else { return }
        let now = Date()
        let due = dueResetAlerts(resetAlerts, now: now, delivered: deliveredResetIDs, sending: sendingResetIDs)
        guard !due.isEmpty else { return }
        let serial = beginStateRequest()
        // Read the server's current preference immediately before delivery.
        // If it is unavailable, skip the alert rather than risk showing one
        // after the user turned the setting off in the web app.
        let request = makeRequest(path: "api/state")
        performRequest(request) { [weak self] data, response, _ in
            guard let data = data, (response as? HTTPURLResponse)?.statusCode == 200,
                  let state = try? JSONDecoder().decode(AppState.self, from: data) else { return }
            guard let self = self, !self.quitting else { return }
            guard self.acceptStateResponse(state, serial: serial) else { return }
            self.updateResetAlerts()
            guard state.reset_notifications == true, self.runtime.alertsEnabled() else { return }
            let valid = Set(self.resetAlerts.map(\.id))
            let ready = due.filter { valid.contains($0.id) && !self.deliveredResetIDs.contains($0.id) && !self.sendingResetIDs.contains($0.id) }
            guard !ready.isEmpty else { return }
            for alert in ready { self.sendingResetIDs.insert(alert.id) }
            self.presentResetAlerts(ready)
        }
    }

    private func presentResetAlerts(_ due: [ResetAlert]) {
        #if SWITCHER_LAYOUT_TEST
        for alert in due { sendingResetIDs.remove(alert.id) }
        #else
        UNUserNotificationCenter.current().getNotificationSettings { [weak self] settings in
            DispatchQueue.main.async {
                guard let self = self else { return }
                guard resetAlertPermission(settings).canSend,
                      self.cachedState?.reset_notifications == true, self.runtime.alertsEnabled() else {
                    for alert in due { self.sendingResetIDs.remove(alert.id) }
                    return
                }
                for alert in due {
                    let content = UNMutableNotificationContent()
                    content.title = "\(alert.provider) usage window"
                    content.body = "Provider-reported reset time reached for \(alert.window)."
                    content.sound = .default
                    guard self.runtime.alertsEnabled() else { self.sendingResetIDs.remove(alert.id); continue }
                    UNUserNotificationCenter.current().add(UNNotificationRequest(identifier: alert.id,
                        content: content, trigger: nil)) { [weak self] error in
                        DispatchQueue.main.async {
                            guard let self = self else { return }
                            self.sendingResetIDs.remove(alert.id)
                            if let error = error {
                                NSLog("Switcher reset alert delivery failed: %@", error.localizedDescription)
                            } else {
                                recordDeliveredResetAlert(alert.id, alerts: &self.resetAlerts,
                                    delivered: &self.deliveredResetIDs)
                                self.persistResetAlerts()
                            }
                        }
                    }
                }
            }
        }
        #endif
    }

    // An HTTP response, including 401, means something already owns the port.
    // Recovery never terminates or adopts that external listener.
    func ensureServerRunning(recovering: Bool = false) {
        guard !quitting, !serverStarting, serverProcess == nil else { return }
        serverStarting = true
        let generation = recoveryGeneration
        performRequest(makeRequest(path: "api/state", timeout: 1.5)) { [weak self] _, response, _ in
            guard let self = self, !self.quitting, generation == self.recoveryGeneration else { return }
            self.serverStarting = false
            if response is HTTPURLResponse { return }
            do {
                self.serverProcess = try self.runtime.launchServer { [weak self] id in
                    onMain { self?.ownedServerExited(id) }
                }
                let id = self.serverProcess?.id
                self.runtime.schedule(0.8) { [weak self] in
                    guard let self = self, !self.quitting, self.serverProcess?.id == id else { return }
                    self.fetchStateAsync()
                }
            } catch {
                self.menuActionMessage = "Could not start Switcher server"
                self.rebuildMenu()
                NSLog("Switcher could not start server: %@", error.localizedDescription)
                if recovering { self.scheduleOwnedRecovery() }
            }
        }
    }

    private func ownedServerExited(_ id: UUID) {
        guard !quitting, serverProcess?.id == id else { return }
        serverProcess = nil
        recoveryGeneration += 1
        stableRecoveryGeneration = nil
        _ = beginStateRequest()
        cachedState = nil
        menuActionMessage = "Switcher server stopped"
        rebuildMenu()
        scheduleOwnedRecovery()
    }

    private func scheduleOwnedRecovery() {
        guard !quitting, recoveryAttempts < 3 else { return }
        let delay = pow(2, Double(recoveryAttempts))
        recoveryAttempts += 1
        let generation = recoveryGeneration
        runtime.schedule(delay) { [weak self] in
            guard let self = self, !self.quitting, self.recoveryGeneration == generation else { return }
            self.ensureServerRunning(recovering: true)
        }
    }

    func post(path: String, method: String = "POST", body: [String: Any]? = nil, timeout: TimeInterval = 90,
              completion: @escaping (Result<Data, Error>) -> Void) {
        func attempt(retry: Bool) {
            let request = makeRequest(path: path, method: method, body: body, timeout: timeout)
            performRequest(request) { [weak self] data, response, error in
                guard let self = self, !self.quitting else { return }
                if retry, (response as? HTTPURLResponse)?.statusCode == 401,
                   !signedBy(request, self.runtime.deviceToken()) {
                    attempt(retry: false)
                    return
                }
                completion(menuHTTPResult(data, response: response, error: error))
            }
        }
        attempt(retry: true)
    }

    // MARK: menu construction

    func rebuildMenu() {
        menu.removeAllItems()
        providerItems.removeAll()
        providerHovers.removeAll()
        countdownLabels.removeAll()
        updateExhaustionDeadline()
        let contentWidth = menuWidth - 2 * edgeInset

        // Header: app icon with name and version beside it, block centered.
        palette = Palette.current()
        let state = cachedState
        hoverCards = []
        loadHover = nil
        let headerView = NSView(frame: NSRect(x: 0, y: 0, width: menuWidth, height: 58))
        let nameFont = NSFont.systemFont(ofSize: 14, weight: .semibold)
        let versionFont = NSFont.systemFont(ofSize: 11)
        let versionText = "v" + (state?.version ?? "0.0.0")
        let textColumn = max(textWidth("Switcher", font: nameFont), textWidth(versionText, font: versionFont))
        let blockWidth = 36 + 10 + textColumn
        let blockX = (menuWidth - blockWidth) / 2
        let logo = NSImageView(frame: NSRect(x: blockX, y: 11, width: 36, height: 36))
        logo.image = Bundle.main.image(forResource: "AppIcon") ?? NSApp.applicationIconImage
        headerView.addSubview(logo)
        let nameField = label("Switcher", font: nameFont, color: inkColor)
        nameField.frame = NSRect(x: blockX + 46, y: 30, width: textColumn, height: 17)
        headerView.addSubview(nameField)
        let versionField = label(versionText, font: versionFont, color: dimColor)
        versionField.frame = NSRect(x: blockX + 46, y: 14, width: textColumn, height: 14)
        headerView.addSubview(versionField)
        // Manual usage refresh, trailing edge of the header.
        let refresh = SpinnerButton(symbol: "arrow.clockwise", size: 26, color: dimColor)
        refresh.frame.origin = NSPoint(x: menuWidth - edgeInset - 26, y: 16)
        refresh.onClicked = { [weak self] in self?.refreshUsage() }
        refresh.setBusy(usageRefreshRunning)
        refreshButton = refresh
        headerView.addSubview(refresh)
        menu.addItem(menuItemWithView(headerView))

        if state == nil {
            let row = NSView(frame: NSRect(x: 0, y: 0, width: menuWidth, height: 36))
            let field = label("Switcher on this Mac isn’t answering", font: NSFont.systemFont(ofSize: 12.5), color: dimColor)
            field.frame = NSRect(x: edgeInset, y: 10, width: contentWidth, height: 16)
            row.addSubview(field)
            menu.addItem(menuItemWithView(row))
        } else {
            // The paired host stopped answering: say what this Mac does about
            // it, so an empty or stale list never looks like a broken app.
            if let remote = state?.remote, let host = remote.host, !host.isEmpty,
               remote.away == true || (remote.role == "client" && remote.connected == false) {
                let away = remote.away == true
                let own = (state?.accounts ?? []).count
                let text = away
                    ? (own > 0 ? "\(host) isn’t answering · using this Mac’s accounts" : "\(host) isn’t answering · add an account to keep working")
                    : "Can’t reach \(host) · switching to this Mac’s accounts soon"
                let row = NSView(frame: NSRect(x: 0, y: 0, width: menuWidth, height: 34))
                let dot = NSView(frame: NSRect(x: edgeInset, y: 14, width: 7, height: 7))
                dot.wantsLayer = true
                dot.layer?.cornerRadius = 3.5
                dot.layer?.backgroundColor = NSColor.systemOrange.cgColor
                row.addSubview(dot)
                let note = label(text, font: NSFont.systemFont(ofSize: 12), color: dimColor)
                note.frame = NSRect(x: edgeInset + 15, y: 9, width: contentWidth - 15, height: 16)
                note.lineBreakMode = .byTruncatingTail
                note.toolTip = away ? "Switcher checks \(host) every few seconds and goes back to it by itself." : nil
                row.addSubview(note)
                menu.addItem(menuItemWithView(row))
            }
            let visible = (state?.order ?? ["codex", "claude", "grok", "opencode"])
                .filter { !(state?.hidden ?? []).contains($0) }
                .filter { providerID in
                    !(state?.accounts ?? []).filter { $0.provider == providerID }.isEmpty
                }
            for (position, providerID) in visible.enumerated() {
                if position > 0 {
                    menu.addItem(menuItemWithView(spacerView(height: 12)))
                }
                let accounts = (state?.accounts ?? []).filter { $0.provider == providerID }
                menu.addItem(menuItemWithView(sectionHead(providerID, contentWidth: contentWidth,
                    syncPhase: claudeSyncPhase, onSync: { [weak self] in self?.syncClaudeSessions() })))
                if providerID == "claude", !nativeSwitchMessage.isEmpty {
                    let row = NSView(frame: NSRect(x: 0, y: 0, width: menuWidth, height: 40))
                    let note = label(nativeSwitchMessage, font: NSFont.systemFont(ofSize: 11), color: dimColor)
                    note.maximumNumberOfLines = 2
                    note.frame = NSRect(x: edgeInset, y: 5, width: contentWidth, height: 32)
                    note.toolTip = nativeSwitchMessage
                    row.addSubview(note)
                    menu.addItem(menuItemWithView(row))
                }
                if providerID == "claude" && (claudeSyncPhase == "success" || claudeSyncPhase == "error") {
                    let feedback = NSView(frame: NSRect(x: 0, y: 0, width: menuWidth, height: 48))
                    if claudeSyncPhase == "error" {
                        let details = NSButton(title: "Sync failed · Details", target: self, action: #selector(showClaudeSyncError))
                        details.isBordered = false
                        details.contentTintColor = .systemRed
                        details.frame = NSRect(x: edgeInset, y: 10, width: contentWidth, height: 26)
                        feedback.addSubview(details)
                    } else {
                        let text = label("Claude sessions synced\n" + claudeSyncDetail,
                            font: NSFont.systemFont(ofSize: 11), color: dimColor)
                        text.maximumNumberOfLines = 2
                        text.frame = NSRect(x: edgeInset, y: 5, width: contentWidth, height: 38)
                        text.toolTip = claudeSyncDetail
                        feedback.addSubview(text)
                    }
                    menu.addItem(menuItemWithView(feedback))
                }
                let card = providerCard(providerID: providerID, accounts: accounts,
                    contentWidth: contentWidth, showUsageBars: state?.menu_usage_bars ?? true)
                let item = menuItemWithView(centered(card))
                providerItems[providerID] = item
                providerHovers[providerID] = card as? HoverCard
                menu.addItem(item)
            }
        }

        loadGauges = [:]
        loadShape = nil
        fleetGauges = [:]
        fleetCells = [:]
        fleetNotes = [:]
        fleetHovers = []
        fleetShape = nil
        if state != nil, let fleet = systemFleet {
            let items = fleetItems(fleet, contentWidth: contentWidth)
            if !items.isEmpty {
                menu.addItem(menuItemWithView(spacerView(height: 12)))
                for item in items { menu.addItem(item) }
            }
            fleetShape = fleet.shape
        } else if state != nil, let load = systemLoad {
            menu.addItem(menuItemWithView(spacerView(height: 12)))
            menu.addItem(menuItemWithView(loadHead(load)))
            menu.addItem(menuItemWithView(centered(loadCard(load, contentWidth: contentWidth))))
            loadShape = load.shape
        }

        awakeStatusLabel = nil
        awakeSummaryLabel = nil
        if let awake = state?.awake, awake.supported {
            menu.addItem(menuItemWithView(spacerView(height: 12)))
            menu.addItem(menuItemWithView(awakeHead(awake, contentWidth: contentWidth)))
            if !awakeCollapsed {
                menu.addItem(menuItemWithView(centered(awakeCard(awake, contentWidth: contentWidth))))
            }
        }

        menu.addItem(.separator())

        // Bottom actions: equal-width buttons, text vertically centered.
        let installAvailable = state?.update?.update_available == true
        let updateTitle = installProgress != nil ? "Installing…" : updateActionRunning ? "Working…"
            : installAvailable ? "Install update" : updateCheckNote ?? "Check for updates"
        let buttonWidth = (menuWidth - 2 * edgeInset - 10) / 2
        let actionRow = NSView(frame: NSRect(x: 0, y: 0, width: menuWidth, height: 46))
        let webCard = cardView(width: buttonWidth, height: 38)
        webCard.frame.origin = NSPoint(x: edgeInset, y: 4)
        let webButton = NSButton(title: "Open web app", target: self, action: #selector(openWebApp))
        webButton.isBordered = false
        webButton.font = NSFont.systemFont(ofSize: 13, weight: .medium)
        webButton.frame = NSRect(x: 0, y: 9, width: buttonWidth, height: 20)
        webButton.alignment = .center
        webButton.attributedTitle = NSAttributedString(string: webButton.title, attributes: [
            .font: NSFont.systemFont(ofSize: 13, weight: .medium), .foregroundColor: inkColor,
            .paragraphStyle: centeredParagraph])
        webCard.addSubview(webButton)
        actionRow.addSubview(webCard)
        let updateCard = cardView(width: buttonWidth, height: 38)
        updateCard.frame.origin = NSPoint(x: edgeInset + buttonWidth + 10, y: 4)
        let updateButton = NSButton(title: updateTitle,
            target: self, action: #selector(runUpdate))
        updateButton.isEnabled = !updateActionRunning
        updateButton.isBordered = false
        updateButton.font = NSFont.systemFont(ofSize: 13, weight: .medium)
        updateButton.frame = NSRect(x: 0, y: 9, width: buttonWidth, height: 20)
        updateButton.alignment = .center
        updateButton.attributedTitle = NSAttributedString(string: updateButton.title, attributes: [
            .font: NSFont.systemFont(ofSize: 13, weight: .medium),
            .foregroundColor: updateTitle == updateCheckNote ? accentColor : inkColor,
            .paragraphStyle: centeredParagraph])
        updateCard.addSubview(updateButton)
        actionRow.addSubview(updateCard)
        menu.addItem(menuItemWithView(actionRow))
        installProgressView = nil
        if let progress = installProgress {
            let card = UpdateProgressView(width: contentWidth, release: installRelease, progress: progress)
            installProgressView = card
            menu.addItem(menuItemWithView(centered(card, verticalPadding: 4)))
        } else if !(menuActionMessage.isEmpty ? menuNote : menuActionMessage).isEmpty {
            let message = menuActionMessage.isEmpty ? menuNote : menuActionMessage
            let feedback = NSView(frame: NSRect(x: 0, y: 0, width: menuWidth, height: 26))
            let text = label(message, font: NSFont.systemFont(ofSize: 11), color: dimColor)
            text.frame = NSRect(x: edgeInset, y: 5, width: contentWidth, height: 16)
            text.toolTip = message
            feedback.addSubview(text)
            menu.addItem(menuItemWithView(feedback))
        }

        if let row = hostUpdateRow(contentWidth: contentWidth) {
            menu.addItem(menuItemWithView(centered(row, verticalPadding: 4)))
        }

        menu.addItem(menuItemWithView(centered(settingsCard(contentWidth: contentWidth,
            alerts: state?.reset_notifications == true), verticalPadding: 4)))
        if let advanced = advancedItem() {
            menu.addItem(advanced)
        }

        let quitItem = NSMenuItem(title: "Quit Switcher", action: #selector(quit), keyEquivalent: "q")
        quitItem.target = self
        menu.addItem(quitItem)
    }

    // Row metrics: top pad, title, gap, usage lines, bottom pad.
    let rowTopPad: CGFloat = 9
    let titleHeight: CGFloat = 15
    let titleUsageGap: CGFloat = 4
    let usageLineHeight: CGFloat = 15
    let rowBottomPad: CGFloat = 8

    func providerCard(providerID: String, accounts: [Account], contentWidth: CGFloat,
                      showUsageBars: Bool) -> NSView {
        let height = accounts.reduce(CGFloat(0)) { $0 + rowHeight(for: $1) }
        let card = cardView(width: contentWidth, height: height)
        if let hover = card as? HoverCard { hoverCards.append(hover) }
        // Column widths shared by every row in this card (measured with the
        // medium weight, the wider of the two title weights).
        let measureFont = NSFont.systemFont(ofSize: 12.5, weight: .medium)
        // An unknown plan's tidied name can run long; it truncates rather
        // than squeezing the emails.
        let planColumn = accounts
            .compactMap { planLabel($0.plan) }
            .map { min(textWidth("· " + $0, font: measureFont), 120) }.max() ?? 0
        let emailColumn = accounts.map { textWidth($0.email, font: measureFont) }.max() ?? 0
        var y = height
        let handedBack = cachedState?.handed_back == true
        for (index, account) in accounts.enumerated() {
            let fullH = rowHeight(for: account)
            let editing = limitEditingID == account.id
            let strip = editing ? limitStripHeight : 0
            let rowH = fullH - strip
            y -= fullH
            if editing {
                card.addSubview(limitStrip(account, contentWidth: contentWidth, y: y))
            }

            let row = ClickableRow(frame: NSRect(x: 0, y: y + strip, width: contentWidth, height: rowH))
            if !account.isLocalAGY {
                row.onClicked = { [weak self] in
                    self?.activateAccount(account)
                }
            }

            // Email + plan. Plans sit in one column per card: the email
            // column is as wide as the widest email that still leaves room
            // for the widest plan; longer emails truncate with an ellipsis.
            let textX = cardInset
            let planText = planLabel(account.plan).map { "· " + $0 } ?? ""
            let bankedText = bankedResetText(account.reset_credits) ?? ""
            let bankedFont = NSFont.systemFont(ofSize: 10.5)
            let bankedWidth = bankedText.isEmpty ? CGFloat(0) : textWidth(bankedText, font: bankedFont)
            let exhausted = !account.selected && (account.exhausted_until.map { $0 > Date().timeIntervalSince1970 } ?? false)
            // Cached bars stay on screen when checks fail, so say when they
            // are old or the account can no longer refresh at all.
            let badge: (text: String, color: NSColor, tip: String)?
            switch account.health?.condition {
            case "needs_relogin":
                badge = ("Sign in again", warnColor, "This account's login no longer refreshes; use Relogin in Switcher")
            case _ where exhausted:
                badge = ("Out of usage", warnColor, "")
            case _ where account.at_limit == true && (account.usage_limit ?? 0) > 0:
                badge = ("At limit", warnColor, limitTip(account))
            case "usage_stale" where account.usage?.windows?.isEmpty == false,
                 "usage_unavailable" where account.usage?.windows?.isEmpty == false:
                badge = ("Usage stale", dimColor, "Usage could not be checked recently; these numbers may be old")
            default:
                badge = nil
            }
            let titleFont = NSFont.systemFont(ofSize: 12.5, weight: account.selected ? .medium : .regular)
            let titleColor = account.selected ? accentColor : inkColor
            let clusterWidth = (badge != nil ? 90 + (account.selected ? 22 : 0) : (account.selected ? 14 : 0)) +
                (bankedWidth > 0 ? bankedWidth + 8 : 0)
            let offersLimit = limitOffered(account) && !handedBack
            let limitSpace: CGFloat = offersLimit ? 16 + (clusterWidth > 0 ? 6 : 0) : 0
            let trailingWidth = clusterWidth + limitSpace
            let titleWidth = contentWidth - textX - cardInset - trailingWidth - 8
            let titleY = rowH - rowTopPad - titleHeight
            let emailWidth = planColumn > 0 ? max(0, min(emailColumn, titleWidth - planColumn - 6)) : max(0, min(emailColumn, titleWidth))
            let emailField = label(account.email, font: titleFont, color: titleColor)
            emailField.frame = NSRect(x: textX, y: titleY, width: emailWidth, height: titleHeight)
            let email = BlurredLabel(field: emailField)
            row.addSubview(email)
            var limitButton: LimitButton?
            if offersLimit {
                // Left of the badge, banked resets and check mark.
                let clusterMinX: CGFloat
                if badge != nil {
                    clusterMinX = contentWidth - cardInset - 90 - (account.selected ? 22 : 0) - (bankedWidth > 0 ? bankedWidth + 8 : 0)
                } else if bankedWidth > 0 {
                    clusterMinX = contentWidth - cardInset - (account.selected ? 22 : 0) - bankedWidth
                } else {
                    clusterMinX = contentWidth - cardInset - (account.selected ? 14 : 0)
                }
                let limit = account.usage_limit ?? 0
                let tint = account.at_limit == true && limit > 0 ? warnColor : limit > 0 || editing ? accentColor : dimColor
                let button = LimitButton(frame: NSRect(x: clusterMinX - (clusterWidth > 0 ? 6 : 0) - 16, y: titleY - 0.5, width: 16, height: 16),
                    tint: tint, pinned: limit > 0 || editing, tip: limitTip(account))
                button.onClicked = { [weak self] in self?.toggleLimitChoices(account.id) }
                row.addSubview(button)
                limitButton = button
            }
            row.onHover = { hovering in
                email.reveal(hovering)
                limitButton?.setHovered(hovering)
            }
            if !planText.isEmpty {
                let plan = label(planText, font: titleFont, color: titleColor)
                plan.frame = NSRect(x: textX + emailWidth + 6, y: titleY, width: planColumn, height: titleHeight)
                plan.toolTip = planLabel(account.plan)
                row.addSubview(plan)
            }
            if bankedWidth > 0 {
                let banked = label(bankedText, font: bankedFont, color: warnColor)
                banked.alignment = .right
                banked.toolTip = "Banked usage-limit resets available"
                banked.frame = NSRect(x: contentWidth - cardInset - (account.selected ? 22 : 0) - bankedWidth,
                                      y: titleY, width: bankedWidth, height: titleHeight)
                row.addSubview(banked)
            }

            let nativeSelectionBlock: CGFloat = account.native_switch_available == true ? titleUsageGap + usageLineHeight : 0
            if nativeSelectionBlock > 0 {
                let selection = label("Claude Code \(account.native_active == true ? "active" : "idle") · Proxy \(account.active ? "active" : "idle")",
                    font: NSFont.systemFont(ofSize: 10.5), color: dimColor)
                selection.frame = NSRect(x: textX, y: titleY - titleUsageGap - usageLineHeight,
                    width: contentWidth - textX - cardInset, height: usageLineHeight)
                row.addSubview(selection)
            }

            // Stable label and percentage columns, with resets trailing.
            let usageFont = NSFont.systemFont(ofSize: 11)
            let valueFont = NSFont.monospacedDigitSystemFont(ofSize: 11, weight: .regular)
            let resetFont = NSFont.systemFont(ofSize: 10.5)
            let windows = menuWindows(account)
            let layout = usageLayout(windows: windows, titleY: titleY,
                lineWidth: contentWidth - textX - cardInset, contentWidth: contentWidth, textX: textX,
                cardInset: cardInset, lineHeight: usageLineHeight, titleGap: titleUsageGap + nativeSelectionBlock,
                showBars: showUsageBars)
            for (window, line) in zip(windows, layout.lines) {
                let left = max(0, min(100, 100 - window.used_percent))
                if let barFrame = line.bar, window.menu_value == nil {
                    let track = NSView(frame: barFrame)
                    track.wantsLayer = true
                    track.layer?.backgroundColor = dimColor.withAlphaComponent(0.24).cgColor
                    track.layer?.cornerRadius = 1.5
                    track.layer?.masksToBounds = true
                    if window.uncapped == true {
                        // No spending limit: a full bar with a sheen that keeps
                        // passing through it, still when motion is reduced.
                        let fill = NSView(frame: NSRect(origin: .zero, size: barFrame.size))
                        fill.wantsLayer = true
                        fill.layer?.backgroundColor = accentColor.cgColor
                        fill.layer?.cornerRadius = 1.5
                        fill.layer?.masksToBounds = true
                        let sheen = CAGradientLayer()
                        sheen.frame = CGRect(x: -barFrame.width, y: 0, width: barFrame.width, height: barFrame.height)
                        sheen.colors = [NSColor.white.withAlphaComponent(0).cgColor,
                                        NSColor.white.withAlphaComponent(0.7).cgColor,
                                        NSColor.white.withAlphaComponent(0).cgColor]
                        sheen.startPoint = CGPoint(x: 0, y: 0.5)
                        sheen.endPoint = CGPoint(x: 1, y: 0.5)
                        fill.layer?.addSublayer(sheen)
                        if !NSWorkspace.shared.accessibilityDisplayShouldReduceMotion {
                            let flow = CABasicAnimation(keyPath: "position.x")
                            flow.fromValue = -barFrame.width / 2
                            flow.toValue = barFrame.width * 1.5
                            flow.duration = 2.4
                            flow.repeatCount = .infinity
                            sheen.add(flow, forKey: "flow")
                        }
                        track.addSubview(fill)
                    } else if left > 0 {
                        let fill = NSView(frame: NSRect(x: 0, y: 0,
                            width: barFrame.width * CGFloat(left) / 100, height: barFrame.height))
                        fill.wantsLayer = true
                        fill.layer?.backgroundColor = accentColor.cgColor
                        fill.layer?.cornerRadius = 1.5
                        track.addSubview(fill)
                    }
                    row.addSubview(track)
                    // Where the usage limit moves Switcher away: a short
                    // line across the bar, at the share the account keeps.
                    if let limit = account.usage_limit, limit > 0, window.uncapped != true, limitWindowLabels.contains(window.label) {
                        let tick = NSView(frame: NSRect(x: barFrame.minX + barFrame.width * CGFloat(min(limit, 95)) / 100 - 0.75,
                            y: barFrame.minY - 2.5, width: 1.5, height: barFrame.height + 5))
                        tick.wantsLayer = true
                        tick.layer?.backgroundColor = inkColor.withAlphaComponent(0.7).cgColor
                        tick.layer?.cornerRadius = 0.75
                        tick.toolTip = "Switcher moves away at \(limit)% left"
                        row.addSubview(tick)
                    }
                }
                let name = label(window.label + ":", font: usageFont, color: dimColor)
                name.frame = line.label
                row.addSubview(name)
                let shown = usageValueText(window)
                let value = label(shown.text, font: valueFont, color: window.limit != nil || window.uncapped == true || window.menu_value != nil ? inkColor : dimColor)
                value.toolTip = shown.tip
                value.lineBreakMode = .byTruncatingTail
                value.frame = line.value
                row.addSubview(value)
                if let reset = line.resetText, let frame = line.reset {
                    let resetLabel = label(reset, font: resetFont, color: dimColor)
                    resetLabel.toolTip = window.menu_tip ?? exactResetTime(window.resets_at)
                    if let timestamp = window.resets_at { countdownLabels.append((resetLabel, timestamp)) }
                    resetLabel.alignment = .right
                    resetLabel.frame = frame
                    row.addSubview(resetLabel)
                }
            }

            if account.selected {
                let check = NSImageView(frame: layout.checkmark)
                check.image = NSImage(systemSymbolName: "checkmark", accessibilityDescription: nil)
                check.contentTintColor = accentColor
                check.toolTip = account.native_switch_available == true ? "Claude Code native login active" : "Account in use"
                row.addSubview(check)
            }
            if let badge {
                let note = label(badge.text, font: NSFont.systemFont(ofSize: 10.5), color: badge.color)
                note.alignment = .right
                if !badge.tip.isEmpty { note.toolTip = badge.tip }
                note.frame = NSRect(x: contentWidth - cardInset - 90 - (account.selected ? 22 : 0) - (bankedWidth > 0 ? bankedWidth + 8 : 0),
                                    y: titleY, width: 90, height: 14)
                row.addSubview(note)
            }

            if index < accounts.count - 1 {
                let divider = NSView(frame: NSRect(x: cardInset, y: y, width: contentWidth - 2 * cardInset, height: 1))
                divider.wantsLayer = true
                divider.layer?.backgroundColor = cardBorderColor.cgColor
                card.addSubview(divider)
            }
            card.addSubview(row)
        }
        return card
    }

    func rowHeight(for account: Account) -> CGFloat {
        let windows = CGFloat(menuWindows(account).count)
        let usageBlock = windows > 0 ? titleUsageGap + windows * usageLineHeight : 0
        let selectionBlock = account.native_switch_available == true ? titleUsageGap + usageLineHeight : 0
        let strip = limitEditingID == account.id ? limitStripHeight : 0
        return rowTopPad + titleHeight + selectionBlock + usageBlock + rowBottomPad + strip
    }

    // MARK: usage limits

    // The limit choices open under their account: a line saying what a
    // limit does, then one chip per share.
    let limitStripHeight: CGFloat = 2 + 14 + 6 + 24 + 10

    func limitStrip(_ account: Account, contentWidth: CGFloat, y: CGFloat) -> NSView {
        let strip = NSView(frame: NSRect(x: 0, y: y, width: contentWidth, height: limitStripHeight))
        let inner = contentWidth - 2 * cardInset
        let limit = account.usage_limit ?? 0
        let text = limit > 0 ? "Switches away at \(limit)% left, keeping it for the chat apps"
            : "Keep a share of the weekly usage for the chat apps"
        let note = label(text, font: NSFont.systemFont(ofSize: 10.5), color: dimColor)
        note.frame = NSRect(x: cardInset, y: limitStripHeight - 2 - 14, width: inner, height: 14)
        note.toolTip = "At that much left, Switcher moves to the account with the most usage left, and does not move back on its own."
        strip.addSubview(note)
        let choices = limitChoiceValues(for: account)
        let gap: CGFloat = 6, chipHeight: CGFloat = 24
        let chipWidth = floor((inner - gap * CGFloat(choices.count - 1)) / CGFloat(choices.count))
        for (index, value) in choices.enumerated() {
            let frame = NSRect(x: cardInset + CGFloat(index) * (chipWidth + gap), y: 10, width: chipWidth, height: chipHeight)
            let chip = ChipButton(title: value == 0 ? "Off" : "\(value)%", selected: value == limit, frame: frame)
            chip.setAccessibilityLabel(value == 0 ? "No usage limit" : "Keep \(value)%")
            chip.onClicked = { [weak self] in
                guard let self = self else { return }
                if value == limit { self.toggleLimitChoices(account.id); return }
                self.setUsageLimit(account, value)
            }
            strip.addSubview(chip)
        }
        return strip
    }

    func toggleLimitChoices(_ id: String) {
        guard !limitSaving else { return }
        limitEditingID = limitEditingID == id ? nil : id
        rebuildMenu()
    }

    // setUsageLimit saves an account's limit. While this Mac uses a host's
    // accounts the request goes to the host, where the limit applies for
    // every Mac.
    func setUsageLimit(_ account: Account, _ limit: Int) {
        guard !quitting, !limitSaving else { return }
        limitSaving = true
        post(path: "api/accounts/\(account.id)", method: "PATCH", body: ["usage_limit": limit], timeout: 15) { [weak self] result in
            guard let self = self else { return }
            self.limitSaving = false
            switch result {
            case .success:
                self.limitEditingID = nil
                var note = limit > 0 ? "Switches away at \(limit)% left" : "No usage limit"
                if let remote = self.cachedState?.remote, remote.role == "client", let host = remote.host, !host.isEmpty {
                    note += " · saved on \(host)"
                }
                self.menuNote = note
            case .failure(let error):
                self.runtime.showError("Could not set the usage limit", error.localizedDescription)
            }
            self.rebuildMenu()
            self.fetchStateAsync()
        }
    }

    // MARK: load card

    func loadHead(_ load: SystemLoad) -> NSView {
        let head = NSView(frame: NSRect(x: 0, y: 0, width: menuWidth, height: 32))
        let icon = NSImageView(frame: NSRect(x: edgeInset, y: 5, width: 22, height: 22))
        icon.image = NSImage(systemSymbolName: load.remote == true ? "server.rack" : "cpu", accessibilityDescription: nil)?
            .withSymbolConfiguration(NSImage.SymbolConfiguration(pointSize: 15, weight: .medium))
        icon.contentTintColor = inkColor
        head.addSubview(icon)
        let nameFont = NSFont.systemFont(ofSize: 13, weight: .semibold)
        let title = loadTitle(load)
        let name = label(title, font: nameFont, color: inkColor)
        name.frame = NSRect(x: edgeInset + 22 + 10, y: 8,
            width: min(ceil(textWidth(title, font: nameFont)), menuWidth - 2 * edgeInset - 32 - 80), height: 16)
        head.addSubview(name)
        // A live dot, breathing while readings come in.
        let dot = NSView(frame: NSRect(x: menuWidth - edgeInset - 7, y: 12.5, width: 7, height: 7))
        dot.wantsLayer = true
        dot.layer?.cornerRadius = 3.5
        dot.layer?.backgroundColor = (load.available ? accentColor : dimColor.withAlphaComponent(0.5)).cgColor
        #if !SWITCHER_LAYOUT_TEST
        if load.available && !NSWorkspace.shared.accessibilityDisplayShouldReduceMotion {
            let breathe = CABasicAnimation(keyPath: "opacity")
            breathe.fromValue = 1
            breathe.toValue = 0.3
            breathe.duration = 1
            breathe.autoreverses = true
            breathe.repeatCount = .infinity
            dot.layer?.add(breathe, forKey: "breathe")
        }
        #endif
        head.addSubview(dot)
        // A card with a reading opens the load page; a chevron says so.
        var noteEnd = dot.frame.minX - 6
        if load.available {
            let chevron = NSImageView(frame: NSRect(x: dot.frame.minX - 6 - 9, y: 9, width: 9, height: 14))
            chevron.image = NSImage(systemSymbolName: "chevron.right", accessibilityDescription: nil)?
                .withSymbolConfiguration(NSImage.SymbolConfiguration(pointSize: 9, weight: .semibold))
            chevron.contentTintColor = dimColor
            head.addSubview(chevron)
            noteEnd = chevron.frame.minX - 4
        }
        let note = label(load.remote == true ? "Host load" : "Load", font: NSFont.systemFont(ofSize: 11), color: dimColor)
        note.alignment = .right
        note.frame = NSRect(x: name.frame.maxX + 8, y: 8, width: noteEnd - name.frame.maxX - 8, height: 15)
        head.addSubview(note)
        head.toolTip = load.remote == true ? "How busy \(title) is: the Mac whose accounts this one uses" : "How busy this Mac is"
        return head
    }

    func loadCard(_ load: SystemLoad, contentWidth: CGFloat) -> NSView {
        guard load.available else {
            let card = cardView(width: contentWidth, height: 40)
            let note = label(loadReasonText(load), font: NSFont.systemFont(ofSize: 12), color: dimColor)
            note.frame = NSRect(x: cardInset, y: 12, width: contentWidth - 2 * cardInset, height: 16)
            card.addSubview(note)
            return card
        }
        let pad: CGFloat = 6
        let card = cardView(width: contentWidth, height: LoadGaugeView.height + 14 + 10)
        let column = floor((contentWidth - 2 * pad) / 3)
        var gauges: [String: LoadGaugeView] = [:]
        for (index, spec) in loadKinds.enumerated() {
            let gauge = LoadGaugeView(kind: spec.kind, title: spec.title, width: column)
            gauge.frame.origin = NSPoint(x: pad + CGFloat(index) * column, y: 10)
            gauge.show(load.value(spec.kind), detail: loadDetail(spec.kind, load), animated: false)
            card.addSubview(gauge)
            gauges[spec.kind] = gauge
        }
        // The whole card opens the load page: what is using the computer,
        // by app. It lies over the rings, tinting them on hover.
        let link = ClickableRow(frame: card.bounds)
        link.layer?.cornerRadius = 10
        link.toolTip = "See what is using \(loadTitle(load))"
        link.setAccessibilityElement(true)
        link.setAccessibilityRole(.button)
        link.setAccessibilityLabel("See what is using \(loadTitle(load))")
        link.onClicked = { [weak self] in self?.openLoadPage() }
        card.addSubview(link)
        loadHover = card as? HoverCard
        if let hover = loadHover { hoverCards.append(hover) }
        loadGauges = gauges
        return card
    }

    // MARK: every computer's load

    // fleetItems draws the computers chosen in Settings in their layout:
    // rings for each, one row each, or the busiest reading of all of them.
    func fleetItems(_ fleet: LoadFleet, contentWidth: CGFloat) -> [NSMenuItem] {
        let machines = fleet.shown
        guard !machines.isEmpty else { return [] }
        var items: [NSMenuItem] = []
        switch fleet.resolvedLayout {
        case "rows":
            let live = machines.contains { $0.available }
            items.append(menuItemWithView(fleetHead(symbol: "display.2", title: "Computers", tag: nil,
                note: "\(machines.count)", live: live, chevron: false,
                tip: "How busy your computers are; choose them in the dashboard's Settings")))
            items.append(menuItemWithView(centered(fleetRowsCard(machines, contentWidth: contentWidth))))
        case "peak":
            let reporting = machines.filter { $0.available }.count
            let note = reporting == machines.count ? "\(machines.count) computers" : "\(reporting) of \(machines.count) reporting"
            items.append(menuItemWithView(fleetHead(symbol: "flame", title: "Busiest", tag: nil, note: note,
                live: reporting > 0, chevron: reporting > 0,
                tip: "The highest reading of each, across \(machines.map(fleetName).joined(separator: ", "))")))
            items.append(menuItemWithView(centered(fleetPeakCard(machines, contentWidth: contentWidth))))
        default:
            for (index, m) in machines.enumerated() {
                if index > 0 { items.append(menuItemWithView(spacerView(height: 4))) }
                let tip = m.id == "self" ? "How busy this Mac is"
                    : m.role == "host" ? "How busy \(fleetName(m)) is: the computer whose accounts this one uses"
                    : "How busy \(fleetName(m)) is"
                items.append(menuItemWithView(fleetHead(symbol: fleetSymbol(m), title: fleetName(m), tag: fleetTag(m),
                    note: nil, live: m.available, chevron: m.available, tip: tip)))
                items.append(menuItemWithView(centered(fleetRingsCard(m, contentWidth: contentWidth))))
            }
        }
        return items
    }

    // fleetHead is a section head: an icon, a name with its tag, a note on
    // the right, and a live dot that breathes while readings come in.
    func fleetHead(symbol: String, title: String, tag: String?, note: String?, live: Bool, chevron: Bool, tip: String) -> NSView {
        let head = NSView(frame: NSRect(x: 0, y: 0, width: menuWidth, height: 30))
        let icon = NSImageView(frame: NSRect(x: edgeInset, y: 5, width: 22, height: 20))
        icon.image = (NSImage(systemSymbolName: symbol, accessibilityDescription: nil)
            ?? NSImage(systemSymbolName: "desktopcomputer", accessibilityDescription: nil))?
            .withSymbolConfiguration(NSImage.SymbolConfiguration(pointSize: 14, weight: .medium))
        icon.contentTintColor = inkColor
        head.addSubview(icon)
        let dot = NSView(frame: NSRect(x: menuWidth - edgeInset - 7, y: 11.5, width: 7, height: 7))
        dot.wantsLayer = true
        dot.layer?.cornerRadius = 3.5
        dot.layer?.backgroundColor = (live ? accentColor : dimColor.withAlphaComponent(0.5)).cgColor
        #if !SWITCHER_LAYOUT_TEST
        if live && !NSWorkspace.shared.accessibilityDisplayShouldReduceMotion {
            let breathe = CABasicAnimation(keyPath: "opacity")
            breathe.fromValue = 1
            breathe.toValue = 0.3
            breathe.duration = 1
            breathe.autoreverses = true
            breathe.repeatCount = .infinity
            dot.layer?.add(breathe, forKey: "breathe")
        }
        #endif
        head.addSubview(dot)
        var right = dot.frame.minX - 6
        if chevron {
            let mark = NSImageView(frame: NSRect(x: right - 9, y: 8, width: 9, height: 14))
            mark.image = NSImage(systemSymbolName: "chevron.right", accessibilityDescription: nil)?
                .withSymbolConfiguration(NSImage.SymbolConfiguration(pointSize: 9, weight: .semibold))
            mark.contentTintColor = dimColor
            head.addSubview(mark)
            right = mark.frame.minX - 4
        }
        let noteFont = NSFont.systemFont(ofSize: 11)
        var noteWidth: CGFloat = 0
        if let note = note, !note.isEmpty {
            noteWidth = min(ceil(textWidth(note, font: noteFont)) + 2, 140)
            let field = label(note, font: noteFont, color: dimColor)
            field.alignment = .right
            field.frame = NSRect(x: right - noteWidth, y: 7, width: noteWidth, height: 15)
            head.addSubview(field)
            right -= noteWidth + 8
        }
        // The name takes what is left; the tag sits after it, and the name
        // gives way first so the two never overlap.
        let nameX = edgeInset + 22 + 9
        let nameFont = NSFont.systemFont(ofSize: 13, weight: .semibold)
        let tagFont = NSFont.systemFont(ofSize: 10, weight: .semibold)
        let tagWidth = tag.map { ceil(textWidth($0, font: tagFont)) + 12 } ?? 0
        let room = right - nameX - (tag == nil ? 0 : tagWidth + 6)
        let nameWidth = max(20, min(ceil(textWidth(title, font: nameFont)) + 1, room))
        let name = label(title, font: nameFont, color: inkColor)
        name.frame = NSRect(x: nameX, y: 7, width: nameWidth, height: 16)
        head.addSubview(name)
        if let tag = tag {
            let pill = NSView(frame: NSRect(x: name.frame.maxX + 6, y: 7.5, width: tagWidth, height: 15))
            pill.wantsLayer = true
            pill.layer?.cornerRadius = 7.5
            pill.layer?.backgroundColor = dimColor.withAlphaComponent(0.16).cgColor
            let text = label(tag, font: tagFont, color: dimColor)
            text.alignment = .center
            text.frame = NSRect(x: 0, y: 1, width: tagWidth, height: 13)
            pill.addSubview(text)
            head.addSubview(pill)
        }
        head.toolTip = tip
        return head
    }

    // fleetLink lies over a card or a row and opens the load page.
    func fleetLink(frame: NSRect, id: String?, name: String) -> ClickableRow {
        let link = ClickableRow(frame: frame)
        let what = id == nil ? "See every computer's load" : "See what is using \(name)"
        link.toolTip = what
        link.setAccessibilityElement(true)
        link.setAccessibilityRole(.button)
        link.setAccessibilityLabel(what)
        link.onClicked = { [weak self] in self?.openLoadPage(id) }
        return link
    }

    func fleetOffCard(_ m: FleetMachine, contentWidth: CGFloat) -> NSView {
        let card = cardView(width: contentWidth, height: 40)
        let note = label(fleetOffText(m), font: NSFont.systemFont(ofSize: 12), color: dimColor)
        note.frame = NSRect(x: cardInset, y: 12, width: contentWidth - 2 * cardInset, height: 16)
        note.toolTip = fleetOffTip(m)
        card.addSubview(note)
        fleetNotes[m.id] = note
        return card
    }

    // A computer's rings: two without a graphics reading, not an empty
    // third. The card opens its load page.
    func fleetRingsCard(_ m: FleetMachine, contentWidth: CGFloat) -> NSView {
        guard m.available else { return fleetOffCard(m, contentWidth: contentWidth) }
        let kinds = fleetKinds([m])
        let pad: CGFloat = 6
        let card = cardView(width: contentWidth, height: LoadGaugeView.height + 14 + 10)
        let column = floor((contentWidth - 2 * pad) / CGFloat(kinds.count))
        for (index, spec) in kinds.enumerated() {
            let gauge = LoadGaugeView(kind: spec.kind, title: spec.title, width: column)
            gauge.frame.origin = NSPoint(x: pad + CGFloat(index) * column, y: 10)
            gauge.show(fleetValue(m, spec.kind), detail: loadDetail(spec.kind, m.load), animated: false)
            card.addSubview(gauge)
            fleetGauges["\(m.id)|\(spec.kind)"] = gauge
        }
        let link = fleetLink(frame: card.bounds, id: m.id, name: fleetName(m))
        link.layer?.cornerRadius = 10
        card.addSubview(link)
        if let hover = card as? HoverCard { fleetHovers.append(hover); hoverCards.append(hover) }
        return card
    }

    // The busiest reading of each kind across the computers, and where.
    func fleetPeakCard(_ machines: [FleetMachine], contentWidth: CGFloat) -> NSView {
        let top = fleetPeak(machines)
        guard !top.isEmpty else {
            return fleetOffCard(machines.first ?? FleetMachine(id: "none", available: false), contentWidth: contentWidth)
        }
        let kinds = fleetKinds(machines)
        let pad: CGFloat = 6
        let card = cardView(width: contentWidth, height: LoadGaugeView.height + 14 + 10)
        let column = floor((contentWidth - 2 * pad) / CGFloat(kinds.count))
        for (index, spec) in kinds.enumerated() {
            let gauge = LoadGaugeView(kind: spec.kind, title: spec.title, width: column)
            gauge.frame.origin = NSPoint(x: pad + CGFloat(index) * column, y: 10)
            let best = top[spec.kind]
            gauge.show(best?.value, detail: best.map { "on \(fleetName($0.machine))" } ?? "", animated: false)
            card.addSubview(gauge)
            fleetGauges["peak|\(spec.kind)"] = gauge
        }
        let link = fleetLink(frame: card.bounds, id: nil, name: "")
        link.layer?.cornerRadius = 10
        card.addSubview(link)
        if let hover = card as? HoverCard { fleetHovers.append(hover); hoverCards.append(hover) }
        return card
    }

    // One row per computer: its name, then a value and a bar for each
    // kind under the column heads. A name too long is cut short, never
    // drawn over the values.
    func fleetRowsCard(_ machines: [FleetMachine], contentWidth: CGFloat) -> NSView {
        let kinds = fleetKinds(machines)
        let pad: CGFloat = 12, gap: CGFloat = 9, headHeight: CGFloat = 20, rowHeight: CGFloat = 34, inset: CGFloat = 4
        let cell = FleetCellView.width
        let height = inset + headHeight + CGFloat(machines.count) * rowHeight + inset
        let card = cardView(width: contentWidth, height: height)
        func cellX(_ index: Int) -> CGFloat {
            contentWidth - pad - CGFloat(kinds.count - index) * cell - CGFloat(kinds.count - 1 - index) * gap
        }
        let headFont = NSFont.systemFont(ofSize: 9.5, weight: .semibold)
        for (index, spec) in kinds.enumerated() {
            let title = label(spec.title.uppercased(), font: headFont, color: dimColor)
            title.alignment = .right
            title.frame = NSRect(x: cellX(index) - 8, y: height - inset - headHeight + 3, width: cell + 8, height: 13)
            card.addSubview(title)
        }
        let nameX = pad + 16 + 7
        let nameRoom = cellX(0) - gap - nameX
        for (index, m) in machines.enumerated() {
            let y = height - inset - headHeight - CGFloat(index + 1) * rowHeight
            if index > 0 {
                let divider = NSView(frame: NSRect(x: pad, y: y + rowHeight, width: contentWidth - 2 * pad, height: 1))
                divider.wantsLayer = true
                divider.layer?.backgroundColor = cardBorderColor.cgColor
                card.addSubview(divider)
            }
            let row: NSView
            if m.available {
                let link = fleetLink(frame: NSRect(x: inset, y: y, width: contentWidth - 2 * inset, height: rowHeight),
                    id: m.id, name: fleetName(m))
                row = link
            } else {
                row = NSView(frame: NSRect(x: inset, y: y, width: contentWidth - 2 * inset, height: rowHeight))
                row.toolTip = fleetOffTip(m)
            }
            card.addSubview(row)
            let icon = NSImageView(frame: NSRect(x: pad - inset, y: (rowHeight - 16) / 2, width: 16, height: 16))
            icon.image = NSImage(systemSymbolName: fleetSymbol(m), accessibilityDescription: nil)?
                .withSymbolConfiguration(NSImage.SymbolConfiguration(pointSize: 11, weight: .medium))
            icon.contentTintColor = m.id == "self" ? accentColor : dimColor
            row.addSubview(icon)
            let nameFont = NSFont.systemFont(ofSize: 13, weight: .semibold)
            let name = label(fleetName(m), font: nameFont, color: m.available ? inkColor : dimColor)
            if m.available {
                name.frame = NSRect(x: nameX - inset, y: (rowHeight - 16) / 2, width: nameRoom, height: 16)
                name.toolTip = fleetTag(m).map { "\(fleetName(m)) (\($0))" } ?? fleetName(m)
                row.addSubview(name)
                for (kindIndex, spec) in kinds.enumerated() {
                    let view = FleetCellView(kind: spec.kind)
                    view.frame.origin = NSPoint(x: cellX(kindIndex) - inset, y: (rowHeight - FleetCellView.height) / 2)
                    view.show(fleetValue(m, spec.kind), animated: false)
                    view.setAccessibilityLabel("\(fleetName(m)) \(spec.title)")
                    row.addSubview(view)
                    fleetCells["\(m.id)|\(spec.kind)"] = view
                }
            } else {
                // The note takes the room it needs from the right; the name
                // gets the rest.
                let noteFont = NSFont.systemFont(ofSize: 12)
                let text = fleetOffText(m)
                let full = contentWidth - pad - nameX
                let noteWidth = min(ceil(textWidth(text, font: noteFont)) + 2, full * 0.62)
                let nameWidth = max(20, min(ceil(textWidth(fleetName(m), font: nameFont)) + 1, full - noteWidth - 8))
                name.frame = NSRect(x: nameX - inset, y: (rowHeight - 16) / 2, width: nameWidth, height: 16)
                row.addSubview(name)
                let note = label(text, font: noteFont, color: dimColor)
                note.alignment = .right
                note.frame = NSRect(x: contentWidth - pad - noteWidth - inset, y: (rowHeight - 15) / 2, width: noteWidth, height: 15)
                row.addSubview(note)
                fleetNotes[m.id] = note
            }
        }
        if let hover = card as? HoverCard { fleetHovers.append(hover); hoverCards.append(hover) }
        return card
    }

    // applyFleet moves the rings and bars to a new reading, and draws the
    // section anew only when it changes shape: other computers chosen,
    // another layout, a reading gone or back.
    func applyFleet(_ fleet: LoadFleet) {
        let previous = systemFleet
        systemFleet = fleet
        let hadLoad = systemLoad != nil
        systemLoad = nil
        guard previous != fleet || hadLoad, cachedState != nil else { return }
        guard !hadLoad, fleet.shape == fleetShape else {
            rebuildMenu()
            return
        }
        let now = Date().timeIntervalSince1970
        let machines = fleet.shown
        let top = fleetPeak(machines)
        for (key, gauge) in fleetGauges {
            let parts = key.split(separator: "|", maxSplits: 1).map(String.init)
            guard parts.count == 2 else { continue }
            if parts[0] == "peak" {
                let best = top[parts[1]]
                gauge.show(best?.value, detail: best.map { "on \(fleetName($0.machine))" } ?? "", animated: true)
            } else if let m = machines.first(where: { $0.id == parts[0] }) {
                gauge.show(fleetValue(m, parts[1]), detail: loadDetail(parts[1], m.load), animated: true)
            }
        }
        for (key, view) in fleetCells {
            let parts = key.split(separator: "|", maxSplits: 1).map(String.init)
            guard parts.count == 2, let m = machines.first(where: { $0.id == parts[0] }) else { continue }
            view.show(fleetValue(m, parts[1]), animated: true)
        }
        for (id, note) in fleetNotes {
            if let m = machines.first(where: { $0.id == id }) { note.stringValue = fleetOffText(m, now: now) }
        }
    }

    // Start at login and, while they are on, reset alerts: one card with a
    // compact row each. The alerts row says in a few words what macOS
    // allows; the full sentence is its tooltip. Using the paired host and
    // handing the tools back are rarer, in the Advanced submenu.
    func settingsCard(contentWidth: CGFloat, alerts: Bool) -> NSView {
        let row: CGFloat = 34, inner = contentWidth - 2 * cardInset
        let toggles: [(title: String, tip: String, isOn: Bool, changed: () -> Void)] = [
            ("Start at login", "", startAtLoginEnabled(), { [weak self] in self?.toggleStartAtLogin() })]
        let rows = CGFloat(toggles.count + (alerts ? 1 : 0))
        let card = cardView(width: contentWidth, height: rows * row + rows - 1)
        for (index, item) in toggles.enumerated() {
            let top = card.frame.height - CGFloat(index + 1) * row - CGFloat(index)
            if index > 0 {
                let divider = NSView(frame: NSRect(x: cardInset, y: top + row, width: inner, height: 1))
                divider.wantsLayer = true
                divider.layer?.backgroundColor = cardBorderColor.cgColor
                card.addSubview(divider)
            }
            let title = label(item.title, font: NSFont.systemFont(ofSize: 13), color: inkColor)
            title.frame = NSRect(x: cardInset, y: top + 9, width: inner - 48, height: 16)
            if !item.tip.isEmpty { title.toolTip = item.tip }
            card.addSubview(title)
            let toggle = ToggleSwitch(isOn: item.isOn)
            toggle.frame.origin = NSPoint(x: contentWidth - cardInset - 40, y: top + 5)
            let changed = item.changed
            toggle.onChanged = { _ in changed() }
            toggle.setAccessibilityLabel(item.title)
            card.addSubview(toggle)
        }
        guard alerts else { return card }

        let divider = NSView(frame: NSRect(x: cardInset, y: row, width: inner, height: 1))
        divider.wantsLayer = true
        divider.layer?.backgroundColor = cardBorderColor.cgColor
        card.addSubview(divider)
        let titleFont = NSFont.systemFont(ofSize: 13)
        let title = label("Reset alerts", font: titleFont, color: inkColor)
        let titleWidth = ceil(textWidth(title.stringValue, font: titleFont))
        title.frame = NSRect(x: cardInset, y: 9, width: titleWidth, height: 16)
        card.addSubview(title)
        let permission = notificationPermission
        let canSend = permission?.canSend == true
        let testFont = NSFont.systemFont(ofSize: 12.5, weight: .medium)
        let testWidth = ceil(textWidth("Send test", font: testFont)) + 8
        let test = NSButton(title: "Send test", target: self, action: #selector(testResetAlert))
        test.isBordered = false
        test.isEnabled = canSend
        test.attributedTitle = NSAttributedString(string: test.title, attributes: [
            .font: testFont, .foregroundColor: canSend ? accentColor : dimColor])
        test.frame = NSRect(x: contentWidth - cardInset - testWidth + 4, y: 8, width: testWidth, height: 18)
        test.setAccessibilityLabel("Send a test reset alert")
        card.addSubview(test)
        let statusText = permission.map { $0.short.isEmpty ? $0.message : $0.short } ?? "Checking permission"
        let status = label(statusText, font: NSFont.systemFont(ofSize: 11.5), color: canSend || permission == nil ? dimColor : warnColor)
        let statusX = title.frame.maxX + 8
        status.frame = NSRect(x: statusX, y: 8.5, width: test.frame.minX - 8 - statusX, height: 15)
        status.toolTip = permission?.message
        card.addSubview(status)
        return card
    }

    // MARK: keep awake

    // The section header opens and closes the section. Closed, it still
    // says whether the Mac is being kept awake.
    func awakeHead(_ state: AwakeState, contentWidth: CGFloat) -> NSView {
        let head = TapArea(frame: NSRect(x: 0, y: 0, width: menuWidth, height: 32))
        let icon = NSImageView(frame: NSRect(x: edgeInset, y: 5, width: 22, height: 22))
        icon.image = NSImage(systemSymbolName: "moon.zzz.fill", accessibilityDescription: nil)?
            .withSymbolConfiguration(NSImage.SymbolConfiguration(pointSize: 15, weight: .medium))
        icon.contentTintColor = inkColor
        head.addSubview(icon)
        let nameFont = NSFont.systemFont(ofSize: 13, weight: .semibold)
        let name = label("Keep awake", font: nameFont, color: inkColor)
        name.frame = NSRect(x: edgeInset + 22 + 10, y: 8, width: ceil(textWidth(name.stringValue, font: nameFont)), height: 16)
        head.addSubview(name)
        let chevron = NSImageView(frame: NSRect(x: menuWidth - edgeInset - 12, y: 10, width: 12, height: 12))
        chevron.image = NSImage(systemSymbolName: awakeCollapsed ? "chevron.right" : "chevron.down", accessibilityDescription: nil)?
            .withSymbolConfiguration(NSImage.SymbolConfiguration(pointSize: 10, weight: .semibold))
        chevron.contentTintColor = dimColor
        head.addSubview(chevron)
        if awakeCollapsed {
            let summary = awakeSummary(state)
            let attention = state.error.map { !$0.isEmpty } ?? false
            let field = label(summary.text, font: NSFont.systemFont(ofSize: 12, weight: .medium),
                color: attention ? warnColor : summary.on ? accentColor : dimColor)
            field.alignment = .right
            field.frame = NSRect(x: name.frame.maxX + 10, y: 8, width: chevron.frame.minX - 8 - name.frame.maxX - 10, height: 16)
            field.toolTip = attention ? state.error : awakeStatusText(state)
            head.addSubview(field)
            awakeSummaryLabel = field
        }
        head.toolTip = awakeCollapsed ? "Show keep awake" : "Hide keep awake"
        head.setAccessibilityRole(.disclosureTriangle)
        head.setAccessibilityLabel("Keep awake")
        head.setAccessibilityValue(awakeCollapsed ? 0 : 1)
        head.onClicked = { [weak self] in self?.toggleAwakeSection() }
        return head
    }

    func toggleAwakeSection() {
        awakeCollapsed.toggle()
        awakeShowingTimes = false
        runtime.saveFlag(awakeCollapsedKey, awakeCollapsed)
        rebuildMenu()
    }

    // The chip that matches the running session, if any.
    func selectedAwakeChip(_ state: AwakeState) -> String? {
        guard state.active else { return nil }
        if state.until == nil { return "∞" }
        return awakeChoice == "∞" ? nil : awakeChoice
    }

    func awakeCard(_ state: AwakeState, contentWidth: CGFloat) -> NSView {
        let inner = contentWidth - 2 * cardInset
        let chipGap: CGFloat = 8, chipHeight: CGFloat = 26
        let chipWidth = floor((inner - 3 * chipGap) / 4)
        let notice = awakeNotice(state)
        // Heights, top to bottom.
        let top: CGFloat = 12, status: CGFloat = 24, chips = 2 * chipHeight + chipGap, hint: CGFloat = 14,
            options: CGFloat = 22, option: CGFloat = 30, lid: CGFloat = 34, bottom: CGFloat = 12
        var height = top + status + 12 + chips + 8 + hint + 8 + options
        if awakeOptionsOpen { height += 2 * option }
        height += 10 + 1 + 10 + lid
        if notice != nil { height += 6 + 28 }
        height += bottom
        let card = cardView(width: contentWidth, height: height)
        var y = height - top

        // Status line and the main switch: on means until turned off.
        y -= status
        let statusField = label(awakeStatusText(state), font: NSFont.systemFont(ofSize: 13), color: inkColor)
        statusField.frame = NSRect(x: cardInset, y: y + 4, width: inner - 48, height: 17)
        card.addSubview(statusField)
        awakeStatusLabel = statusField
        let main = ToggleSwitch(isOn: state.active)
        main.frame.origin = NSPoint(x: contentWidth - cardInset - 40, y: y)
        main.onChanged = { [weak self] on in
            if on { self?.startAwake(minutes: 0, choice: "∞") } else { self?.stopAwake() }
        }
        card.addSubview(main)
        y -= 12

        // Two rows of four chips: durations, or clock times for "Until…".
        let selected = selectedAwakeChip(state)
        var chipSpecs: [(String, Bool, () -> Void)] = []
        if awakeShowingTimes {
            for date in awakeUntilChoices() {
                let title = awakeClock(date)
                chipSpecs.append((title, false, { [weak self] in
                    self?.awakeShowingTimes = false
                    self?.startAwake(until: date)
                }))
            }
            chipSpecs.append(("Back", false, { [weak self] in
                self?.awakeShowingTimes = false
                self?.rebuildMenu()
            }))
        } else {
            for preset in awakePresets {
                let isOn = selected == preset.label
                chipSpecs.append((preset.label, isOn, { [weak self] in
                    if isOn { self?.stopAwake() } else { self?.startAwake(minutes: preset.minutes, choice: preset.label) }
                }))
            }
            let untilOn = selected == "until"
            chipSpecs.append(("Until…", untilOn, { [weak self] in
                if untilOn { self?.stopAwake(); return }
                self?.awakeShowingTimes = true
                self?.rebuildMenu()
            }))
        }
        for (index, spec) in chipSpecs.enumerated() {
            let row = CGFloat(index / 4), column = CGFloat(index % 4)
            let frame = NSRect(x: cardInset + column * (chipWidth + chipGap),
                               y: y - chipHeight - row * (chipHeight + chipGap), width: chipWidth, height: chipHeight)
            let chip = ChipButton(title: spec.0, selected: spec.1, frame: frame)
            chip.onClicked = spec.2
            card.addSubview(chip)
        }
        y -= chips + 8

        y -= hint
        let hintField = label(awakeShowingTimes ? "Keep the Mac awake until this time" : "Click a chip to start. Click it again to stop",
            font: NSFont.systemFont(ofSize: 11), color: dimColor)
        hintField.frame = NSRect(x: cardInset, y: y, width: inner, height: hint)
        card.addSubview(hintField)
        y -= 8

        // Options disclosure.
        y -= options
        let disclosure = TapArea(frame: NSRect(x: cardInset - 4, y: y, width: inner + 8, height: options))
        let chevron = NSImageView(frame: NSRect(x: 4, y: 5, width: 12, height: 12))
        chevron.image = NSImage(systemSymbolName: awakeOptionsOpen ? "chevron.down" : "chevron.right", accessibilityDescription: nil)?
            .withSymbolConfiguration(NSImage.SymbolConfiguration(pointSize: 10, weight: .semibold))
        chevron.contentTintColor = dimColor
        disclosure.addSubview(chevron)
        let optionsField = label("Options", font: NSFont.systemFont(ofSize: 12.5, weight: .medium), color: dimColor)
        optionsField.frame = NSRect(x: 22, y: 3, width: 120, height: 16)
        disclosure.addSubview(optionsField)
        disclosure.onClicked = { [weak self] in
            guard let self = self else { return }
            self.awakeOptionsOpen.toggle()
            self.rebuildMenu()
        }
        card.addSubview(disclosure)
        if awakeOptionsOpen {
            let floor = state.battery_floor ?? 10
            let rows: [(String, Bool, (Bool) -> Void)] = [
                ("Allow the display to sleep", state.allow_display_sleep == true,
                 { [weak self] on in self?.patchAwake(["allow_display_sleep": on]) }),
                ("Stop below \(floor > 0 ? floor : 10)% battery", floor > 0,
                 { [weak self] on in self?.patchAwake(["battery_floor": on ? 10 : 0]) }),
            ]
            for row in rows {
                y -= option
                let field = label(row.0, font: NSFont.systemFont(ofSize: 12.5), color: inkColor)
                field.frame = NSRect(x: cardInset, y: y + 7, width: inner - 50, height: 16)
                card.addSubview(field)
                let toggle = ToggleSwitch(isOn: row.1)
                toggle.frame.origin = NSPoint(x: contentWidth - cardInset - 40, y: y + 3)
                toggle.onChanged = row.2
                card.addSubview(toggle)
            }
        }

        y -= 10 + 1
        let divider = NSView(frame: NSRect(x: cardInset, y: y, width: inner, height: 1))
        divider.wantsLayer = true
        divider.layer?.backgroundColor = cardBorderColor.cgColor
        card.addSubview(divider)
        y -= 10

        // Keep going with the lid closed.
        y -= lid
        let lidTitle = label("Keep going with the lid closed", font: NSFont.systemFont(ofSize: 13), color: inkColor)
        lidTitle.frame = NSRect(x: cardInset, y: y + 17, width: inner - 48, height: 17)
        card.addSubview(lidTitle)
        let lidSub = label(awakeLidSubtitle(state), font: NSFont.systemFont(ofSize: 11), color: dimColor)
        lidSub.frame = NSRect(x: cardInset, y: y + 1, width: inner - 48, height: 14)
        lidSub.toolTip = lidSub.stringValue
        card.addSubview(lidSub)
        let lidToggle = ToggleSwitch(isOn: state.lid_closed == true)
        lidToggle.frame.origin = NSPoint(x: contentWidth - cardInset - 40, y: y + 5)
        lidToggle.onChanged = { [weak self] on in self?.setLidClosed(on, ready: state.lid_ready == true) }
        card.addSubview(lidToggle)

        if let notice = notice {
            y -= 6 + 28
            let field = label(notice, font: NSFont.systemFont(ofSize: 11), color: warnColor)
            field.maximumNumberOfLines = 2
            field.lineBreakMode = .byWordWrapping
            field.toolTip = notice
            field.frame = NSRect(x: cardInset, y: y, width: inner, height: 28)
            card.addSubview(field)
        }
        return card
    }

    func startAwake(minutes: Int, choice: String) {
        sendAwake(["on": true, "minutes": minutes], choice: choice)
    }

    func startAwake(until: Date) {
        sendAwake(["on": true, "until": Int(until.timeIntervalSince1970)], choice: "until")
    }

    func stopAwake() {
        sendAwake(["on": false], choice: nil)
    }

    private func sendAwake(_ body: [String: Any], choice: String?) {
        guard !quitting, !awakeBusy else { return }
        awakeBusy = true
        post(path: "api/awake", body: body, timeout: 20) { [weak self] result in
            guard let self = self else { return }
            self.awakeBusy = false
            if case .success = result { self.awakeChoice = choice }
            self.applyAwakeResult(result, title: "Could not change keep awake")
        }
    }

    func patchAwake(_ body: [String: Any]) {
        guard !quitting, !awakeBusy else { return }
        awakeBusy = true
        post(path: "api/awake", method: "PATCH", body: body, timeout: 20) { [weak self] result in
            guard let self = self else { return }
            self.awakeBusy = false
            self.applyAwakeResult(result, title: "Could not change keep awake")
        }
    }

    // The first closed-lid use shows macOS's administrator prompt. The menu
    // closes so the prompt has focus.
    func setLidClosed(_ on: Bool, ready: Bool) {
        guard !quitting, !awakeBusy else { return }
        awakeBusy = true
        let prompts = on && !ready
        if prompts {
            menu.cancelTracking()
            menuActionMessage = "Waiting for the administrator password…"
            rebuildMenu()
        }
        post(path: "api/awake", method: "PATCH", body: ["lid_closed": on], timeout: prompts ? 330 : 20) { [weak self] result in
            guard let self = self else { return }
            self.awakeBusy = false
            if prompts { self.menuActionMessage = "" }
            if case .failure(let error) = result, error.localizedDescription.contains("not entered") {
                self.menuActionMessage = "The closed lid needs the administrator password once"
                self.fetchStateAsync()
                return
            }
            self.applyAwakeResult(result, title: "Could not set up the closed lid")
        }
    }

    private func applyAwakeResult(_ result: Result<Data, Error>, title: String) {
        switch result {
        case .success(let data):
            if let awake = try? JSONDecoder().decode(AwakeState.self, from: data), let state = cachedState {
                if !awake.active { awakeChoice = nil }
                cachedState = state.withAwake(awake)
            }
            rebuildMenu()
            fetchStateAsync()
        case .failure(let error):
            runtime.showError(title, error.localizedDescription)
            rebuildMenu()
            fetchStateAsync()
        }
    }

    // MARK: actions

    func activateAccount(_ account: Account) {
        guard !quitting, switchingAccountID == nil else { return }
        switchingAccountID = account.id
        if account.native_switch_available == true {
            nativeSwitchMessage = "Switching Claude Code login…"
            rebuildMenu()
        }
        post(path: "api/accounts/\(account.id)/activate") { [weak self] result in
            guard let self = self else { return }
            self.switchingAccountID = nil
            switch result {
            case .success(let data):
                let body = try? JSONDecoder().decode(AccountActivationResponse.self, from: data)
                self.nativeSwitchMessage = body?.native?.message ?? ""
            case .failure(let error):
                self.nativeSwitchMessage = ""
                self.runtime.showError("Could not switch account", error.localizedDescription)
            }
            self.rebuildMenu()
            self.fetchStateAsync()
            if !self.nativeSwitchMessage.isEmpty {
                let message = self.nativeSwitchMessage
                self.runtime.schedule(8) { [weak self] in
                    guard let self = self, !self.quitting, self.nativeSwitchMessage == message else { return }
                    self.nativeSwitchMessage = ""
                    self.rebuildMenu()
                }
            }
        }
    }

    func syncClaudeSessions() {
        #if !SWITCHER_LAYOUT_TEST
        guard !quitting, claudeSyncPhase != "running", !claudeSyncConfirming else { return }
        claudeSyncConfirming = true
        menu.cancelTracking()
        NSApp.activate(ignoringOtherApps: true)
        let confirmed = claudeSyncConfirmation().runModal() == .alertSecondButtonReturn
        claudeSyncConfirming = false
        guard confirmed else { return }
        claudeSyncGeneration += 1
        let generation = claudeSyncGeneration
        claudeSyncPhase = "running"
        claudeSyncDetail = ""
        rebuildMenu()
        post(path: "api/claude/sync") { [weak self] result in
            guard let self = self else { return }
            switch result {
            case .success(let data):
                let body = try? JSONDecoder().decode(ClaudeSyncResponse.self, from: data)
                self.claudeSyncPhase = body?.detail == nil ? "error" : "success"
                self.claudeSyncDetail = body?.detail ?? "Invalid session sync response"
            case .failure(let error):
                self.claudeSyncPhase = "error"
                self.claudeSyncDetail = error.localizedDescription
            }
            self.rebuildMenu()
            if self.claudeSyncPhase == "success" {
                self.runtime.schedule(6) { [weak self] in
                    guard let self = self, !self.quitting, self.claudeSyncPhase == "success",
                          self.claudeSyncGeneration == generation else { return }
                    self.claudeSyncPhase = "idle"
                    self.rebuildMenu()
                }
            }
        }
        #endif
    }

    @objc func showClaudeSyncError() {
        runtime.showError("Claude session sync did not complete", claudeSyncDetail)
    }

    @objc func refreshUsage() {
        guard !quitting, !usageRefreshRunning else { return }
        usageRefreshRunning = true
        refreshButton?.setBusy(true)
        post(path: "api/usage/refresh") { [weak self] result in
            guard let self = self else { return }
            self.usageRefreshRunning = false
            self.refreshButton?.setBusy(false)
            switch result {
            case .success:
                self.menuNote = "Usage refresh accepted"
                self.fetchStateAsync()
            case .failure(let error):
                self.menuActionMessage = "Usage refresh failed"
                self.runtime.showError("Could not refresh usage", error.localizedDescription)
            }
            self.rebuildMenu()
        }
    }

    @objc func openWebApp() {
        #if !SWITCHER_LAYOUT_TEST
        NSWorkspace.shared.open(hubURL)
        #endif
    }

    // openLoadPage opens the dashboard's load page: every computer, with
    // what is using the one given (this Mac, the host, or another).
    var openedLoadPage = 0
    private(set) var openedLoadID: String?
    func openLoadPage(_ id: String? = nil) {
        openedLoadPage += 1
        openedLoadID = id
        menu.cancelTracking()
        #if !SWITCHER_LAYOUT_TEST
        let safe = id.flatMap { $0.allSatisfy { $0.isLetter || $0.isNumber } ? $0 : nil }
        if let url = URL(string: hubURL.absoluteString + "/#load" + (safe.map { "/" + $0 } ?? "")) { NSWorkspace.shared.open(url) }
        #endif
    }

    @objc func runUpdate() {
        guard !quitting, !updateActionRunning else { return }
        let install = cachedState?.update?.update_available == true
        updateActionRunning = true
        updateGeneration += 1
        let generation = updateGeneration
        let oldVersion = cachedState?.version
        menuActionMessage = install ? "" : "Checking for updates…"
        if install {
            installProgress = InstallProgress(step: "starting", fraction: 0)
            installRelease = cachedState?.update?.latest
            pollInstallProgress(generation: generation)
        }
        rebuildMenu()
        post(path: install ? "api/update" : "api/update/check", timeout: install ? 660 : 30) { [weak self] result in
            guard let self = self else { return }
            if install {
                if case .failure(let error) = result, (error as NSError).domain == "SwitcherHTTP" {
                    self.finishUpdateFailure(error, install: true)
                } else {
                    // A dropped request may be the restart or a lost
                    // connection; only an answer proves the install done.
                    if case .success = result {
                        self.showInstallProgress(InstallProgress(step: "restarting", fraction: 1))
                    }
                    self.awaitUpdatedServer(oldVersion: oldVersion, generation: generation, remaining: 20)
                }
                return
            }
            switch result {
            case .success(let data):
                struct CheckResponse: Decodable { let update: UpdateInfo? }
                let flat = try? JSONDecoder().decode(UpdateInfo.self, from: data)
                let nested = (try? JSONDecoder().decode(CheckResponse.self, from: data))?.update
                guard let info = flat?.update_available != nil ? flat : nested, info.update_available != nil else {
                    self.finishUpdateFailure(NSError(domain: "SwitcherHTTP", code: 0,
                        userInfo: [NSLocalizedDescriptionKey: "Invalid update metadata response"]), install: false)
                    return
                }
                self.updateActionRunning = false
                // An available update turns the button into Install update
                // and badges the menu bar mark; nothing else needs saying.
                self.menuActionMessage = ""
                self.menuNote = info.latest == nil && info.update_available != true ? "No update metadata available" : ""
                self.updateCheckNote = info.latest != nil && info.update_available != true ? "Up to date" : nil
                _ = self.beginStateRequest()
                if let state = self.cachedState { self.applyMenuState(state.withUpdate(info)) }
                else { self.fetchStateAsync() }
                self.rebuildMenu()
            case .failure(let error): self.finishUpdateFailure(error, install: false)
            }
        }
    }

    // While an install runs, the menu reads its progress a few times a
    // second.
    private func pollInstallProgress(generation: Int) {
        runtime.schedule(0.4) { [weak self] in
            guard let self = self, !self.quitting, self.updateGeneration == generation,
                  let current = self.installProgress, current.step != "restarting" else { return }
            self.performRequest(self.makeRequest(path: "api/update", timeout: 2)) { [weak self] data, response, _ in
                guard let self = self, !self.quitting, self.updateGeneration == generation else { return }
                if (response as? HTTPURLResponse)?.statusCode == 200, let data = data,
                   let answer = try? JSONDecoder().decode(UpdateProgressResponse.self, from: data),
                   let progress = answer.install {
                    // The install checks for the newest release first, which
                    // may be newer than the one the menu knew.
                    if let latest = answer.latest, latest != self.installRelease {
                        self.installRelease = latest
                        self.rebuildMenu()
                    }
                    self.showInstallProgress(progress)
                }
                self.pollInstallProgress(generation: generation)
            }
        }
    }

    // The bar follows the server, but nothing moves it off the restart: a
    // poll answered before the install finished can arrive after it.
    func showInstallProgress(_ progress: InstallProgress) {
        guard let current = installProgress, current.step != "restarting" else { return }
        installProgress = progress
        installProgressView?.show(progress)
    }

    private func finishUpdateFailure(_ error: Error, install: Bool) {
        updateActionRunning = false
        installProgress = nil
        menuActionMessage = install ? "Update installation failed" : "Update check failed"
        rebuildMenu()
        runtime.showError(install ? "Could not install update" : "Could not check for updates", error.localizedDescription)
    }

    private func awaitUpdatedServer(oldVersion: String?, generation: Int, remaining: Int) {
        guard !quitting, updateGeneration == generation else { return }
        guard remaining > 0 else {
            finishUpdateFailure(NSError(domain: NSURLErrorDomain, code: URLError.timedOut.rawValue,
                userInfo: [NSLocalizedDescriptionKey: "Timed out waiting for the updated server"]), install: true)
            return
        }
        runtime.schedule(1.5) { [weak self] in
            guard let self = self, !self.quitting, self.updateGeneration == generation else { return }
            let serial = self.beginStateRequest()
            self.performRequest(self.makeRequest(path: "api/state")) { [weak self] data, response, _ in
                guard let self = self, !self.quitting, self.updateGeneration == generation else { return }
                if (response as? HTTPURLResponse)?.statusCode == 200, let data = data,
                   let state = try? JSONDecoder().decode(AppState.self, from: data),
                   let version = state.version, version != oldVersion {
                    self.updateActionRunning = false
                    self.installProgress = nil
                    self.menuNote = "Updated to \(version)"
                    _ = self.acceptStateResponse(state, serial: serial)
                    self.rebuildMenu()
                } else {
                    self.awaitUpdatedServer(oldVersion: oldVersion, generation: generation, remaining: remaining - 1)
                }
            }
        }
    }

    @objc func toggleStartAtLogin() {
        #if !SWITCHER_LAYOUT_TEST
        if startAtLoginEnabled() {
            try? FileManager.default.removeItem(atPath: launchAgentPath)
        } else {
            let exe = Bundle.main.bundlePath + "/Contents/MacOS/Switcher"
            let plist: [String: Any] = [
                "Label": launchAgentLabel,
                "ProgramArguments": [exe],
                "RunAtLoad": true,
            ]
            let dir = NSHomeDirectory() + "/Library/LaunchAgents"
            try? FileManager.default.createDirectory(atPath: dir, withIntermediateDirectories: true)
            if let data = try? PropertyListSerialization.data(fromPropertyList: plist, format: .xml, options: 0) {
                try? data.write(to: URL(fileURLWithPath: launchAgentPath))
            }
        }
        #endif
    }

    // Stop relying on the paired host, keeping the pairing, or use it again.
    func toggleUseHost() {
        guard let state = cachedState, let host = state.pairedHost else { return }
        let enabled = state.remote?.role != "client"
        post(path: "api/remote/use-host", body: ["enabled": enabled]) { [weak self] result in
            guard let self = self else { return }
            switch result {
            case .success:
                self.menuNote = enabled ? "Using \(host)'s accounts" : "Using this Mac's own accounts"
            case .failure(let error):
                self.menuActionMessage = "The host setting did not change"
                self.runtime.showError("Could not change the host setting", error.localizedDescription)
            }
            self.fetchStateAsync()
            self.rebuildMenu()
        }
    }

    // hostUpdateRow offers to update the paired host's Switcher while this
    // Mac uses it, and follows the host's install once it runs.
    func hostUpdateRow(contentWidth: CGFloat) -> NSView? {
        guard let remote = cachedState?.remote, remote.role == "client", let host = remote.host,
              let update = remote.host_update, update.remote_update == true, let latest = update.latest,
              update.update_available == true || update.install != nil || hostUpdateRunning else { return nil }
        let release = latest.hasPrefix("v") ? String(latest.dropFirst()) : latest
        var title = "Update \(host) to \(release)"
        if let install = update.install, install.step != "updating" {
            let steps = ["downloading": "Downloading", "checking": "Checking", "installing": "Installing", "restarting": "Restarting"]
            title = "Updating \(host): \(steps[install.step ?? ""] ?? "working")"
            if install.step == "downloading", let fraction = install.fraction { title += " \(Int(fraction * 100))%" }
        } else if hostUpdateRunning || update.install != nil {
            title = "Updating \(host)…"
        }
        let card = cardView(width: contentWidth, height: 38)
        let button = NSButton(title: title, target: self, action: #selector(updateHost))
        button.isEnabled = !hostUpdateRunning && update.install == nil
        button.isBordered = false
        button.frame = NSRect(x: 0, y: 9, width: contentWidth, height: 20)
        button.attributedTitle = NSAttributedString(string: title, attributes: [
            .font: NSFont.systemFont(ofSize: 13, weight: .medium), .foregroundColor: accentColor,
            .paragraphStyle: centeredParagraph])
        button.toolTip = update.current.map { "\(host) runs Switcher \($0)" }
        card.addSubview(button)
        return card
    }

    // updateHost has the paired host install the newest Switcher, after
    // asking. The host downloads before it answers, so the request may take
    // minutes; the state poll follows its progress meanwhile.
    @objc func updateHost() {
        guard let remote = cachedState?.remote, let host = remote.host, let latest = remote.host_update?.latest,
              !hostUpdateRunning else { return }
        let release = latest.hasPrefix("v") ? String(latest.dropFirst()) : latest
        menu.cancelTracking()
        guard runtime.confirmHostUpdate(host, release) else { rebuildMenu(); return }
        hostUpdateRunning = true
        menuActionMessage = ""
        rebuildMenu()
        post(path: "api/remote/host-update", body: ["action": "install"], timeout: 600) { [weak self] result in
            guard let self = self else { return }
            self.hostUpdateRunning = false
            switch result {
            case .success:
                self.menuNote = "\(host) is restarting into Switcher \(release)"
            case .failure(let error):
                self.menuActionMessage = "\(host) was not updated"
                self.runtime.showError("Could not update \(host)", error.localizedDescription)
            }
            self.fetchStateAsync()
            self.rebuildMenu()
        }
    }

    // advancedItem holds what is rarely changed: using the paired host, and
    // handing the tools back before removing Switcher. Handed back, this Mac
    // uses no host until it is set up again, so that item waits.
    func advancedItem() -> NSMenuItem? {
        guard let state = cachedState else { return nil }
        let handedBack = state.handed_back == true
        let submenu = NSMenu(title: "Advanced")
        submenu.autoenablesItems = false
        if let host = state.pairedHost {
            let use = NSMenuItem(title: "Use \(host)'s accounts", action: #selector(useHostItem(_:)), keyEquivalent: "")
            use.target = self
            use.state = state.remote?.role == "client" && !handedBack ? .on : .off
            use.isEnabled = !handedBack
            use.toolTip = handedBack
                ? "This Mac's tools are handed back to their providers. Set Switcher up again to use \(host)'s accounts"
                : "Off: this Mac uses its own accounts and stays paired"
            submenu.addItem(use)
        }
        let handBack = NSMenuItem(title: handedBack ? "Set Switcher Up Again…" : "Hand Back to Providers…",
            action: #selector(handBackItem(_:)), keyEquivalent: "")
        handBack.target = self
        handBack.toolTip = handedBack
            ? "Route this Mac's tools through Switcher again"
            : "Undo this Mac's Switcher setup so its tools use their providers directly, for example before removing Switcher. A paired host is not changed"
        submenu.addItem(handBack)
        let item = NSMenuItem(title: "Advanced", action: nil, keyEquivalent: "")
        item.submenu = submenu
        return item
    }

    @objc func useHostItem(_ sender: NSMenuItem) { toggleUseHost() }
    @objc func handBackItem(_ sender: NSMenuItem) { toggleHandBack() }

    // Hand every tool back to its provider, or set Switcher up again; both
    // change how this Mac's tools are routed, so both ask first.
    func toggleHandBack() {
        let on = cachedState?.handed_back != true
        menu.cancelTracking()
        guard runtime.confirmHandBack(on, cachedState?.pairedHost) else { rebuildMenu(); return }
        menuActionMessage = on ? "Handing your tools back…" : "Setting Switcher up again…"
        rebuildMenu()
        post(path: "api/handback", body: ["enabled": on]) { [weak self] result in
            guard let self = self else { return }
            switch result {
            case .success:
                self.menuActionMessage = ""
                self.menuNote = on ? "Handed back. Restart Claude Desktop when you can" : "Switcher is set up again"
            case .failure(let error):
                self.menuActionMessage = on ? "Nothing was handed back" : "Set up again, with problems"
                self.runtime.showError(on ? "Could not hand the tools back" : "Switcher set itself up again, except", error.localizedDescription)
            }
            self.fetchStateAsync()
            self.rebuildMenu()
        }
    }

    @objc func testResetAlert() {
        guard cachedState?.reset_notifications == true else { return }
        sendTestResetAlert { error in
            if let error = error { NSLog("Switcher test alert failed: %@", error) }
        }
    }

    private func stopOwnedServerForQuit() {
        guard !quitting else { return }
        quitting = true
        recoveryGeneration += 1
        updateGeneration += 1
        _ = beginStateRequest()
        serverProcess?.terminate()
        serverProcess = nil
    }

    func applicationWillTerminate(_ notification: Notification) {
        stopOwnedServerForQuit()
    }

    @objc func quit() {
        stopOwnedServerForQuit()
        runtime.terminateApplication()
    }

    // An update replaced Switcher.app while this process kept running the
    // old code. Reopen from disk, which also restarts an owned server.
    func relaunchIfReplaced() {
        guard !quitting, !relaunching, let launched = runtime.launchedAppVersion(),
              let disk = runtime.diskAppVersion(), disk != launched else { return }
        relaunching = true
        NSLog("Switcher %@ was replaced by %@ on disk; relaunching", launched, disk)
        runtime.relaunchApp()
        quit()
    }

    func startAtLoginEnabled() -> Bool {
        #if SWITCHER_LAYOUT_TEST
        return false
        #else
        return FileManager.default.fileExists(atPath: launchAgentPath)
        #endif
    }
}

// MARK: - top-level view builders

func menuItemWithView(_ view: NSView) -> NSMenuItem {
    let item = NSMenuItem()
    item.view = view
    item.isEnabled = false
    return item
}


func spacerView(height: CGFloat) -> NSView {
    NSView(frame: NSRect(x: 0, y: 0, width: menuWidth, height: height))
}

// centered wraps a card in a full menu-width container so NSMenu cannot
// pin it to the left edge. Equal edgeInset on both sides.
func centered(_ card: NSView, verticalPadding: CGFloat = 0) -> NSView {
    let container = NSView(frame: NSRect(x: 0, y: 0, width: menuWidth, height: card.frame.height + 2 * verticalPadding))
    card.frame.origin = NSPoint(x: (menuWidth - card.frame.width) / 2, y: verticalPadding)
    container.addSubview(card)
    return container
}

#if !SWITCHER_LAYOUT_TEST
@main
struct SwitcherApp {
    static func main() {
        if CommandLine.arguments.dropFirst() == ["--notification-status"] {
            let done = DispatchSemaphore(value: 0)
            UNUserNotificationCenter.current().getNotificationSettings { settings in
                let status = resetAlertPermission(settings)
                FileHandle.standardOutput.write(Data((status.message + "\n").utf8))
                done.signal()
            }
            guard done.wait(timeout: .now() + 5) == .success else {
                FileHandle.standardError.write(Data("Could not read macOS notification settings\n".utf8))
                exit(1)
            }
            return
        }
        if CommandLine.arguments.dropFirst() == ["--test-notification"] {
            let done = DispatchSemaphore(value: 0)
            sendTestResetAlert { error in
                if let error = error {
                    FileHandle.standardError.write(Data((error + "\n").utf8))
                    exit(1)
                }
                FileHandle.standardOutput.write(Data("Reset test alert accepted by macOS\n".utf8))
                done.signal()
            }
            guard done.wait(timeout: .now() + 5) == .success else {
                FileHandle.standardError.write(Data("Reset test alert timed out\n".utf8))
                exit(1)
            }
            return
        }
        let app = NSApplication.shared
        let delegate = AppDelegate()
        app.delegate = delegate
        app.setActivationPolicy(.accessory) // menu bar app: no Dock icon
        withExtendedLifetime(delegate) { app.run() }
    }
}
#endif
