import { LayoutDashboard, Radio, Film, Clapperboard, FolderTree, Layers, CalendarClock, Users, Store, Package, Activity, ScrollText,
  Settings, Server, FolderSearch, Bot, Building2, UsersRound, UserCog, KeyRound, Disc, DatabaseZap, Archive, LifeBuoy, Ban, AlertTriangle, Tv2, ShieldCheck, ShieldAlert, CircleArrowUp, Zap, ListChecks, ListPlus, ListVideo, Puzzle, TvMinimalPlay, Webhook, Megaphone } from "lucide-react";

export const can = (user, k) => { const p = user?.permissions || []; return p.includes("*") || p.includes(k); };
export const pageOk = (user, pg) => (pg.any || [pg.key]).some((k) => can(user, k));

// XC VM menus: "Add ..." / "Manage ..." / imports / mass edit under each page ([label, link, permission if not the page one])
const mass = (kind, label) => [label, `/mass-edit?kind=${kind}`, "mass_edit"];

// one entry per admin page = one permission (any: page also shown with one of these permissions) in admin groups (same keys as the API)
export const ADMIN_PAGES = [
  { key: "dashboard", path: "/", label: "Dashboard", icon: LayoutDashboard, group: "Overview" },
  { key: "connections", path: "/connections", label: "Live Connections", icon: Activity, group: "Overview" },
  { key: "streams", path: "/streams", label: "Live Streams", icon: Radio, group: "Content", sub: [["Add stream", "/streams?new=1"], ["Manage streams", "/streams"], mass("streams", "Mass edit streams")] },
  // like XUI: created channels have their own menu (same permission as Live Streams, not a separate one)
  { key: "created_channels", any: ["streams"], noPerm: true, path: "/created-channels", label: "Created Channels", icon: TvMinimalPlay, group: "Content", sub: [["Add created channel", "/created-channels?new=1"], ["Manage created channels", "/created-channels"]] },
  { key: "movies", path: "/movies", label: "Movies", icon: Film, group: "Content", sub: [["Add movie", "/movies?new=1"], ["Import a folder", "/movies?import=folder"], ["Import an M3U list", "/movies?import=m3u"], ["Manage movies", "/movies"], mass("movies", "Mass edit movies")] },
  { key: "series", path: "/series", label: "Series", icon: Clapperboard, group: "Content", sub: [["Add series", "/series?new=1"], ["Manage series", "/series"], ["Add episode", "/episodes?new=1"], ["Manage episodes", "/episodes"], ["Import a folder", "/series?import=folder"], ["Import an M3U list", "/series?import=m3u"], mass("series", "Mass edit series"), mass("episodes", "Mass edit episodes")] },
  { key: "import_list", any: ["streams", "movies", "series"], noPerm: true, path: "/import-list", label: "Import list", icon: ListPlus, group: "Content" },
  { key: "episodes", any: ["series"], path: "/episodes", label: "Episodes", icon: ListVideo, group: "Content", hidden: true },
  { key: "categories", path: "/categories", label: "Categories", icon: FolderTree, group: "Content", sub: [["Add category", "/categories?new=1"], ["Manage categories", "/categories"], ["Category order", "/categories?order=1"]] },
  { key: "bouquets", path: "/bouquets", label: "Bouquets", icon: Layers, group: "Content", sub: [["Add bouquet", "/bouquets?new=1"], ["Manage bouquets", "/bouquets"]] },
  { key: "epg", path: "/epg", label: "TV Guide (EPG)", icon: CalendarClock, group: "Content", sub: [["Add XMLTV source", "/epg?new=1"], ["Guide sources", "/epg"], ["Automatic guide", "/epg?tab=auto"], ["To review", "/epg?tab=review"], ["Guide channels", "/epg?tab=channels"]] },
  { key: "recordings", path: "/recordings", label: "Recordings", icon: Disc, group: "Content", sub: [["Schedule a recording", "/recordings?new=1"], ["Manage recordings", "/recordings"]] },
  { key: "watch_folders", path: "/watch-folders", label: "Watch Folders", icon: FolderSearch, group: "Content", sub: [["Add watch folder", "/watch-folders?new=1"], ["Manage watch folders", "/watch-folders"], ["Results", "/watch-folders?tab=results"]] },
  { key: "providers", path: "/providers", label: "Providers", icon: Building2, group: "Content", sub: [["Add provider", "/providers?new=1"], ["Manage providers", "/providers"]] },
  { key: "lines", path: "/lines", label: "Lines", icon: Users, group: "Business", sub: [["Add line", "/lines?new=1"], ["Manage lines", "/lines"], mass("lines", "Mass edit lines")] },
  { key: "resellers", path: "/resellers", label: "Resellers", icon: Store, group: "Business", sub: [["Add reseller", "/resellers?new=1"], ["Manage resellers", "/resellers"]] },
  { key: "packages", path: "/packages", label: "Packages", icon: Package, group: "Business", sub: [["Add package", "/packages?new=1"], ["Manage packages", "/packages"]] },
  { key: "devices", path: "/devices", label: "MAG & Enigma2", icon: Tv2, group: "Business", sub: [["Add MAG", "/devices?new=1"], ["Manage MAG devices", "/devices"], ["Add Enigma2", "/devices?kind=enigma2&new=1"], ["Manage Enigma2 devices", "/devices?kind=enigma2"]] },
  { key: "tickets", path: "/tickets", label: "Tickets", icon: LifeBuoy, group: "Business" },
  { key: "alerts", path: "/alerts", label: "Resale Alerts", icon: AlertTriangle, group: "Business" },
  { key: "groups", path: "/groups", label: "Groups", icon: UsersRound, group: "Access", sub: [["Add group", "/groups?new=1"], ["Manage groups", "/groups"]] },
  { key: "admins", path: "/admins", label: "Administrators", icon: UserCog, group: "Access", sub: [["Add administrator", "/admins?new=1"], ["Manage administrators", "/admins"]] },
  { key: "access_codes", path: "/access-codes", label: "Access Codes", icon: KeyRound, group: "Access", sub: [["Add access code", "/access-codes?new=1"], ["Manage access codes", "/access-codes"]] },
  { key: "api", path: "/api-access", label: "API", icon: Webhook, group: "Access", sub: [["API keys", "/api-access"], ["Add API address", "/api-access?new=1"]] },
  { key: "servers", path: "/servers", label: "Servers", icon: Server, group: "System", sub: [["Add load balancer", "/servers?new=1"], ["Manage servers", "/servers"]] },
  { key: "proxies", any: ["proxies", "servers"], path: "/proxies", label: "Proxies", icon: ShieldCheck, group: "System", sub: [["Add proxy", "/proxies?new=1"], ["Server protection (VPS)", "/proxies", "servers"], ["Channel sources", "/proxies?tab=sources", "proxies"]] },
  { key: "security", path: "/security", label: "Security Center", icon: ShieldAlert, group: "System" },
  { key: "blocks", path: "/blocks", label: "Blocks", icon: Ban, group: "System", sub: [["IP addresses", "/blocks"], ["Countries", "/blocks?kind=country"], ["Networks (ASN)", "/blocks?kind=asn"], ["Apps / user agents", "/blocks?kind=ua"]] },
  { key: "logs", path: "/logs", label: "Logs", icon: ScrollText, group: "System", sub: [["Activity", "/logs"], ["Stream errors", "/logs?tab=streams"], ["Connection history", "/logs?tab=connections"], ["Client logs", "/logs?tab=clients"], ["Credit ledger", "/logs?tab=credits"]] },
  { key: "backups", path: "/backups", label: "Backups", icon: Archive, group: "System" },
  { key: "import", path: "/import", label: "Import a panel", icon: DatabaseZap, group: "System" },
  { key: "settings", path: "/settings", label: "Settings", icon: Settings, group: "System", sub: [["General", "/settings"], ["Playlists & API", "/settings?tab=playlists"], ["Performance", "/settings?tab=performance"], ["Streaming", "/settings?tab=streaming"], ["Security", "/settings?tab=security"], ["Lines & Resellers", "/settings?tab=lines"], ["Restreamers", "/settings?tab=restreamers"], ["Integrations", "/settings?tab=integrations"], ["MAG & Enigma2", "/settings?tab=devices"], ["Status videos", "/settings?tab=videos"], ["Logs", "/settings?tab=logs"]] },
  { key: "modules", path: "/modules", label: "Modules", icon: Puzzle, group: "System", sub: [["Install a module", "/modules?new=1"], ["Manage modules", "/modules"]] },
  { key: "updates", path: "/updates", label: "Updates", icon: CircleArrowUp, group: "System" },
  { key: "telegram", path: "/telegram", label: "Telegram Bot", icon: Bot, group: "System" },
  // top bar menus (not in the sidebar)
  { key: "quick_tools", label: "Quick Tools", icon: Zap, group: "Tools", top: true },
  { key: "mass_edit", path: "/mass-edit", label: "Mass Edit", icon: ListChecks, group: "Tools", top: true },
  { key: "cards", path: "/cards", label: "Announcement Cards", icon: Megaphone, group: "Tools", top: true },
];

export const RESELLER_PERMS = [
  ["create_subresellers", "Create sub-resellers", "Can create sub-resellers in the groups chosen below and give them credits"],
  ["delete_lines", "Delete lines", "Otherwise lines can only be disabled"],
  ["view_connections", "See who is watching", "Live connections of their own lines"],
  ["view_history", "See connection history", "Past sessions of their own lines (Activity > Connections)"],
  ["view_content", "See the content", "Channels, movies and series of the packages they sell"],
  ["change_usernames", "Change line usernames", ""],
  ["change_passwords", "Change line passwords", ""],
  ["line_restrictions", "Lock lines", "Lock a line to an IP address or an app (user agent)"],
  ["edit_bouquets", "Choose bouquets per line", "Keep part of the package's bouquets and set their order"],
  ["anti_block", "Anti-block lines", "Turn on Force proxy on their lines: a customer blocked by his internet provider goes through a proxy"],
];
