import { BusinessPage } from "./BusinessPage";
import { useCallback, useEffect, useId, useMemo, useRef, useState } from "react";
import { RepairAgentSettings, RepairHistory, RepairMetrics } from "./RepairAgent";
import { DriveBackup } from "./DriveBackup";
import { DealBillingUsage, OpenRouterUsage } from "./OpenRouterDetails";
import {
  Activity,
  AlertTriangle,
  ArrowRight,
  Cable,
  Check,
  ChevronDown,
  ChevronRight,
  CircleGauge,
  Clipboard,
  Download,
  FileClock,
  Menu,
  Pin,
  Plus,
  Power,
  RefreshCw,
  Search,
  ShieldCheck,
  Trash2,
  Upload,
  Wrench,
  X
} from "lucide-react";
import { DealAccess, DealRates } from "./Deal";
import { DealScope, useProviderAPI, useDeal } from "./lib/deal";
import { api, setCSRF } from "./api";
import { LoginScreen, SetupScreen } from "./auth";
import { clipboardBlocked, copyText } from "./clipboard";
import {
  Button,
  EmptyState,
  InlineNotice,
  RateFields,
  Sheet,
  StatusDot,
  statusLabel,
  Toggle,
  useDrawerOverlay
} from "./components";
import { CommandPalette } from "./CommandPalette";
import { useConfirm } from "./ConfirmDialog";
import { KitchenSink } from "./dev/KitchenSink";
import { ErrorBoundary } from "./ErrorBoundary";
import { isMac, useFilterHotkey, useListKeys, useShellHotkeys } from "./keyboard";
import {
  attemptSummary,
  capacityDimensions,
  dimensionNames,
  discoveryFailed,
  humanizeErrorCode,
  keyCheckFailed,
  limitScopeLabel,
  rangeLabel,
  rateSummary,
  rateSummaryFull,
  routingStageLabel
} from "./lib/copy";
import {
  errorMessage,
  formatChartDate,
  formatClockTime,
  formatCompact,
  formatDuration,
  formatLatency,
  formatNumber,
  formatRelativeTime,
  formatResetTime,
  formatUSD,
  maskedSecret
} from "./lib/format";
import { useMediaQuery } from "./lib/hooks";
import {
  credentialBalanceNote,
  credentialPoolState,
  isUnusableKey,
  unusableKeyReason
} from "./lib/keys";
import {
  mergeModelCatalogs,
  normalizeOverview,
  normalizeProviders,
  safeNumber
} from "./lib/normalize";
import { automaticPublicAlias, providerSlugForUI, publishRoutingMode, useRoutingMode } from "./lib/routing-mode";
import { closeActiveDrawerIfAny, useDrawerOpen, useScrollLock } from "./overlays";
import { ModelsPage, RouteSheet, type RouteDraft } from "./pages/models";
import { PlaygroundPage } from "./pages/playground";
import { ShortcutSheet } from "./ShortcutSheet";
import {
  documentTitle,
  pageGroups,
  pagesIn,
  pathFor,
  readRoute,
  useCurrentTitleDetail,
  useTitleDetail,
  useURLChange,
  useURLState,
  writeURL,
  type Page,
  type Route as ConsoleRoute
} from "./routes";
import {
  AccountMenu,
  LoadingScreen,
  NotFoundPage,
  PageHeader,
  PageSkeleton,
  SecretReveal,
  type ThemeChoice,
  type VersionInfo
} from "./shell";
import { Rotor } from "./ui";
import {
  emptyPolicy,
  type Credential,
  type CreditTotals,
  type DiscoveredModel,
  type ImportResult,
  type ModelRoute,
  type Overview,
  type Provider,
  type ProviderStateResult,
  type RatePolicy,
  type RequestLog,
  type RoutingMode,
  type Settings,
  type SettingsUpdateResult
} from "./types";

type AuthPhase = "loading" | "setup" | "login" | "app";

type Note = { id: number; tone: "success" | "danger"; message: string };

/** Past this many the stack is taller than the corner it lives in, and the oldest
 *  message has been on screen long enough to have been read. Errors are exempt from
 *  the timer but not from this — the newest four are the ones that matter. */
const toastLimit = 4;

function App() {
  const [phase, setPhase] = useState<AuthPhase>("loading");
  const [username, setUsername] = useState("");
  const [route, setRoute] = useState<ConsoleRoute>(readRoute);
  const [menuOpen, setMenuOpen] = useState(false);
  // The search over everything the console holds, and the list of every key that
  // opens it. Both are shell state because both are reachable from every page.
  const [paletteOpen, setPaletteOpen] = useState(false);
  const [shortcutsOpen, setShortcutsOpen] = useState(false);
  const [theme, setTheme] = useState<ThemeChoice>(() => {
    const stored = localStorage.getItem("relay-theme");
    return stored === "light" || stored === "dark" ? stored : "system";
  });
  const [gatewayKey, setGatewayKey] = useState("");
  // Why the operator is looking at the login card. A toast cannot answer that: the
  // card replaces the whole screen, so the sentence has to live on the card.
  const [signedOutReason, setSignedOutReason] = useState("");
  const [version, setVersion] = useState<VersionInfo | null>(null);
  const [toasts, setToasts] = useState<Note[]>([]);
  // One timer per message, keyed by id. A timer that outlives its message — because
  // the operator dismissed it, or it was pushed off the end of the stack — fires
  // against an id that is no longer there and does nothing.
  const toastTimers = useRef(new Map<number, number>());
  const toastID = useRef(0);

  // Notifications stack instead of replacing each other. One slot meant a run of
  // messages from a single action — importing a config reports a warning per
  // skipped row — showed only whichever arrived last, and the operator had no way
  // to know the others existed. Failures stay until dismissed, because an error
  // nobody read is an error nobody fixed; everything else leaves on its own, and
  // longer text gets proportionally longer to read it in.
  const notify = useCallback((message: string, tone: "success" | "danger" = "success") => {
    const id = ++toastID.current;
    setToasts((current) => {
      // The same sentence twice is one thing happening twice, not two things. It
      // moves to the front of the queue and re-announces rather than stacking a
      // duplicate the operator now has to dismiss twice.
      const next = [...current.filter((note) => note.message !== message), { id, tone, message }];
      return next.slice(-toastLimit);
    });
    if (tone === "danger") return;
    const linger = Math.min(12000, Math.max(4200, message.length * 55));
    toastTimers.current.set(
      id,
      window.setTimeout(() => {
        toastTimers.current.delete(id);
        setToasts((current) => current.filter((note) => note.id !== id));
      }, linger)
    );
  }, []);

  const dismissToast = useCallback((id: number) => {
    const timer = toastTimers.current.get(id);
    if (timer !== undefined) {
      window.clearTimeout(timer);
      toastTimers.current.delete(id);
    }
    setToasts((current) => current.filter((note) => note.id !== id));
  }, []);

  useEffect(
    () => () => {
      toastTimers.current.forEach((timer) => window.clearTimeout(timer));
      toastTimers.current.clear();
    },
    []
  );

  const checkSession = useCallback(async () => {
    try {
      const setup = await api<{ setup_required: boolean }>("/api/setup/status");
      if (setup.setup_required) {
        setPhase("setup");
        return;
      }
      const session = await api<{ username: string; csrf_token: string }>("/api/auth/session");
      setCSRF(session.csrf_token);
      setUsername(session.username);
      setPhase("app");
    } catch {
      setPhase("login");
    }
  }, []);

  useEffect(() => {
    void checkSession();
    const expired = () => {
      setCSRF("");
      setPhase("login");
      setSignedOutReason("Your session expired, so Rotakey signed you out. Anything you had not saved was not sent.");
    };
    window.addEventListener("relay:session-expired", expired);
    return () => window.removeEventListener("relay:session-expired", expired);
  }, [checkSession]);

  // "Match my system" is resolved here rather than left as a word in the
  // attribute, so the dark palette is one selector instead of two hand-synced
  // copies. Reading the preference through the same media-query hook the layout
  // uses means a system that flips to dark at sunset flips the console with it.
  const systemDark = useMediaQuery("(prefers-color-scheme: dark)");
  const resolvedTheme = theme === "system" ? (systemDark ? "dark" : "light") : theme;

  useEffect(() => {
    document.documentElement.dataset.theme = resolvedTheme;
    // The choice is stored, not the resolution: an operator who picked "match my
    // system" has not picked dark, and next week their system may disagree.
    localStorage.setItem("relay-theme", theme);
    // The browser's own chrome — a phone's address bar, a desktop title bar —
    // takes its colour from this. Read back off the stylesheet rather than
    // restated here, so the canvas has exactly one definition.
    const canvas = getComputedStyle(document.documentElement).getPropertyValue("--surface-canvas").trim();
    if (canvas) document.querySelector('meta[name="theme-color"]')?.setAttribute("content", canvas);
  }, [theme, resolvedTheme]);

  // Whether the rail is off-canvas is a CSS decision at 900px; the shell needs to
  // know it too, so the hidden rail can be taken out of the tab order.
  const isCompact = useMediaQuery("(max-width: 900px)");
  // An inspector is covering a page somewhere below. The shell owns the scrim for
  // it, because the drawer is fixed to the viewport and so is the thing that has
  // to sit behind it — neither is really the page's business.
  const drawerOpen = useDrawerOpen();

  // Escape closes the mobile rail, and while it is open the page behind it does
  // not scroll — otherwise the drawer slides over content that moved underneath.
  // Focus moves into the drawer on open and back to the menu button on close, so
  // a keyboard operator is never left tabbing through a panel they cannot see.
  const menuButton = useRef<HTMLButtonElement | null>(null);
  const rail = useRef<HTMLElement | null>(null);
  // Set when the drawer closes because the operator picked a section rather than
  // dismissing it. Returning focus to the hamburger would be right for a dismissal
  // and wrong here: the page behind has just been replaced, and focus belongs at
  // the top of the new one.
  const navigated = useRef(false);
  const workspace = useRef<HTMLElement | null>(null);
  // Only below 900px is the rail an overlay; above it, it is a column of the page
  // and the page is expected to scroll behind nothing.
  useScrollLock(menuOpen && isCompact);
  useEffect(() => {
    if (!menuOpen) return;
    rail.current?.querySelector<HTMLAnchorElement>(".nav-item")?.focus();
    const onKeyDown = (event: KeyboardEvent) => {
      if (event.key === "Escape") setMenuOpen(false);
    };
    document.addEventListener("keydown", onKeyDown);
    return () => {
      document.removeEventListener("keydown", onKeyDown);
      if (navigated.current) {
        navigated.current = false;
        workspace.current?.focus();
        return;
      }
      menuButton.current?.focus();
    };
  }, [menuOpen]);

  // The rail slides in from the same edge an inspector drawer occupies and outranks
  // it, so opening the menu over an open inspector left two panels stacked with the
  // lower one unreachable. The page underneath is where the operator is going back
  // to; the inspector is not.
  const openMenu = () => {
    closeActiveDrawerIfAny();
    setMenuOpen(true);
  };

  useEffect(() => {
    const loadVersion = () => void api<VersionInfo>("/api/version").then(setVersion).catch(() => undefined);
    loadVersion();
    const timer = window.setInterval(loadVersion, 60 * 60 * 1000);
    return () => window.clearInterval(timer);
  }, []);

  // The address bar is the state, and this reads it back after every change to it
  // — Back and Forward, a nav click, or a selection inside a page writing its own
  // search parameter. The previous object is returned unchanged when the page is
  // the same, so a provider selection on Providers does not re-render the shell
  // and every other page along with it.
  const syncRoute = useCallback(() => {
    setRoute((current) => {
      const next = readRoute();
      return next.page === current.page
        && next.notFound === current.notFound
        && next.canonicalPath === current.canonicalPath
        && next.kitchenSink === current.kitchenSink
        ? current
        : next;
    });
  }, []);
  useURLChange(syncRoute);

  // A path this console can serve but spelled another way — bare /admin, one of
  // the two slugs that were renamed, a stray trailing segment — is corrected in
  // place. A replace, not a push: the operator never chose the other spelling, so
  // Back must not walk them into it.
  useEffect(() => {
    if (route.canonicalPath) writeURL(route.canonicalPath, "replace");
  }, [route.canonicalPath]);

  const titleDetail = useCurrentTitleDetail();
  // Every tab read "Rotakey", so four windows onto the same console named none of
  // them. The signed-out phases get a title too: a browser restoring a session
  // should say what the tab is going to ask for.
  useEffect(() => {
    document.title =
      phase === "loading"
        ? "Rotakey"
        : phase === "setup"
          ? "Set up Rotakey"
          : phase === "login"
            ? "Sign in · Rotakey"
            : route.kitchenSink
              ? "Primitive kit · Rotakey"
              : route.notFound
                ? "Page not found · Rotakey"
                : documentTitle(route.page, titleDetail);
  }, [phase, route.page, route.notFound, route.kitchenSink, titleDetail]);

  /** Go to a path the operator picked. Everything that moves the console between
   *  pages ends up here: the rail, the in-page links, and the search palette,
   *  which deals in finished URLs because every one of its results is one. */
  const goTo = (path: string) => {
    if (menuOpen) navigated.current = true;
    setMenuOpen(false);
    writeURL(path, "push");
  };

  const navigate = (next: Page, query?: Record<string, string>) => goTo(pathFor(next, query));

  // Ctrl+K toggles, so the same keystroke that opened the palette closes it. Both
  // stand down while signed out: there is nothing to search, and asking the
  // gateway for a provider list without a session would only sign the operator
  // out of a session they do not have.
  const togglePalette = useCallback(() => {
    if (phase !== "app") return;
    setPaletteOpen((open) => !open);
  }, [phase]);
  const openShortcuts = useCallback(() => {
    if (phase !== "app") return;
    setShortcutsOpen(true);
  }, [phase]);
  useShellHotkeys({ paletteOpen, onPalette: togglePalette, onShortcuts: openShortcuts });

  // Navigation entries are links, not buttons: an operator can middle-click a
  // section into a new tab, and the status bar shows where each one goes. The
  // click handler keeps it a single-page transition when it is a plain click.
  const navigateFromLink = (event: React.MouseEvent<HTMLAnchorElement>, next: Page) => {
    if (event.metaKey || event.ctrlKey || event.shiftKey || event.altKey || event.button !== 0) return;
    event.preventDefault();
    navigate(next);
  };

  const logout = async () => {
    try {
      await api<void>("/api/auth/logout", { method: "POST" });
    } finally {
      setCSRF("");
      setPhase("login");
    }
  };

  const noteRow = (note: Note) => (
    <div className={`toast toast--${note.tone}`} key={note.id}>
      {note.tone === "success" ? (
        <Check size={16} aria-hidden="true" />
      ) : (
        <AlertTriangle size={16} aria-hidden="true" />
      )}
      <span className="toast__message">{note.message}</span>
      <button
        className="icon-button toast__close"
        onClick={() => dismissToast(note.id)}
        aria-label="Dismiss this message"
      >
        <X size={15} aria-hidden="true" />
      </button>
    </div>
  );
  const failures = toasts.filter((note) => note.tone === "danger");
  const confirmations = toasts.filter((note) => note.tone !== "danger");

  // Two regions, each with a fixed role, and a message renders into whichever one
  // matches its tone. One shared wrapper that swapped role and aria-live at the
  // same moment its text arrived was no better than inserting the region late: a
  // screen reader that had already registered the node as polite could announce an
  // error quietly, or miss it. Failures sit above confirmations so an error is
  // never pushed off-screen by a success.
  const toastDock = (
    <div className="toast-dock">
      <div className="toast-stack" role="alert" aria-live="assertive">
        {failures.map(noteRow)}
      </div>
      <div className="toast-stack" role="status" aria-live="polite">
        {confirmations.map(noteRow)}
      </div>
    </div>
  );

  // The dock is mounted in every phase, not only in the signed-in shell. It used
  // to render after the login branch had already returned, so "Your session
  // expired" was queued while the login card was on screen and then delivered
  // the moment the operator signed back in — announcing the one thing that was
  // no longer true. The login card states the reason itself; the dock carries
  // whatever else was already on screen when the session dropped.
  // The kitchen sink comes before the sign-in branches, not after them. It draws
  // no data and calls no endpoint, so requiring a session — and therefore a
  // running gateway with a database behind it — to look at a page of static
  // specimens would put it out of reach in exactly the situation it exists for:
  // someone changing a shared rule and wanting to see what else moved. It carries
  // the theme switch for the same reason, since the rail is not here to hold one.
  if (import.meta.env.DEV && route.kitchenSink) {
    return (
      <ErrorBoundary scope="page">
        <KitchenSink theme={theme} setTheme={setTheme} />
      </ErrorBoundary>
    );
  }

  if (phase === "loading") {
    return <>{toastDock}<LoadingScreen /></>;
  }
  if (phase === "setup") {
    return (
      <>
        {toastDock}
        <SetupScreen
          onComplete={(name, key, csrf) => {
            setUsername(name);
            setGatewayKey(key);
            setCSRF(csrf);
            setPhase("app");
          }}
        />
      </>
    );
  }
  if (phase === "login") {
    return (
      <>
        {toastDock}
        <LoginScreen
          notice={signedOutReason}
          onLogin={(name, csrf) => {
            setSignedOutReason("");
            setUsername(name);
            setCSRF(csrf);
            setPhase("app");
          }}
        />
      </>
    );
  }

  return (
    <div className="app-shell">
      <a className="skip-link" href="#workspace">Skip to content</a>
      <button
        className={`mobile-scrim ${menuOpen ? "is-visible" : ""}`}
        onClick={() => setMenuOpen(false)}
        aria-label="Close navigation"
        tabIndex={-1}
      />
      {/* The page an inspector is covering. The drawers are fixed to the viewport,
          so what sits behind them is a shell concern; each drawer registers itself
          and this is drawn once, rather than four pages each remembering to. */}
      <button
        className={`drawer-scrim${drawerOpen ? " is-visible" : ""}`}
        onClick={closeActiveDrawerIfAny}
        aria-label="Close panel"
        tabIndex={-1}
      />
      {/* Off-canvas at mobile widths, the rail is still in the document, so it is
          marked inert while closed — otherwise Tab lands on invisible links. */}
      <aside className={`sidebar ${menuOpen ? "is-open" : ""}`} inert={isCompact && !menuOpen} ref={rail}>
        <div className="wordmark">
          <span className="wordmark__mark" aria-hidden="true">
            <Cable size={18} aria-hidden="true" />
          </span>
          <span>
            <strong>ROTAKEY</strong>
            <small>API key gateway</small>
          </span>
        </div>
        {/* The palette's own keystroke is no use to anyone who has not been told
            it exists, so it also has a place to click — at the top of the rail,
            drawn as the field it opens. The chord is printed on it, which is how
            an operator learns the chord. */}
        <button className="rail-search" onClick={() => setPaletteOpen(true)}>
          <Search size={15} aria-hidden="true" />
          <span>Search</span>
          <kbd>{isMac ? "⌘K" : "Ctrl K"}</kbd>
        </button>
        {/* Seven rows in one flat stack made the operator read all seven to find
            one. The bands say why you would be here: watching it, setting it up,
            or using it. Settings belongs to none of those, so it sits alone under
            a rule rather than under a caption written to justify it. */}
        <nav aria-label="Primary navigation">
          {pageGroups.map(({ group, caption }) => (
            <div
              className="nav-group"
              key={group}
              role={caption ? "group" : undefined}
              aria-labelledby={caption ? `nav-group-${group}` : undefined}
            >
              {caption ? (
                <p className="nav-group__caption" id={`nav-group-${group}`}>{caption}</p>
              ) : (
                <hr className="nav-group__rule" />
              )}
              {pagesIn(group).map(({ id, label, summary, icon: Icon }) => {
                const active = !route.notFound && route.page === id;
                return (
                  <a
                    key={id}
                    className={`nav-item ${active ? "is-active" : ""}`}
                    href={pathFor(id)}
                    title={summary}
                    onClick={(event) => navigateFromLink(event, id)}
                    aria-current={active ? "page" : undefined}
                  >
                    <Icon size={17} aria-hidden="true" />
                    <span>{label}</span>
                  </a>
                );
              })}
            </div>
          ))}
        </nav>
        <AccountMenu username={username} version={version} theme={theme} setTheme={setTheme} onSignOut={logout} />
      </aside>

      {/* While the drawer is over the page, the page behind it is inert: without
          this, Tab walks out of the open drawer into the content it covers. The
          scrim sits outside this element so dismissing by click still works. */}
      <div className="workspace" inert={isCompact && menuOpen}>
        <header className="mobile-header">
          <button className="icon-button" onClick={openMenu} aria-label="Open navigation" aria-expanded={menuOpen} ref={menuButton}>
            <Menu size={19} aria-hidden="true" />
          </button>
          <strong>Rotakey</strong>
          {/* The rail's search button is off-canvas at this width, and a phone has
              no Ctrl+K. Without this the palette would be unreachable on the one
              screen size where hunting through lists costs the most. */}
          <button className="icon-button" onClick={() => setPaletteOpen(true)} aria-label="Search Rotakey">
            <Search size={18} aria-hidden="true" />
          </button>
        </header>
        {/* A second boundary, inside the shell. A page that threw used to take the
            navigation with it, so the only way to another page was a reload; now
            the rail, the account menu and the message dock stay up beside the
            failure. Keyed by page so walking away from a broken screen and back
            re-runs it instead of showing the panel forever. */}
        <main className="main-pane" id="workspace" tabIndex={-1} ref={workspace}>
          <ErrorBoundary scope="page" key={route.notFound ? "not-found" : route.page}>
            {route.notFound && <NotFoundPage navigate={navigate} />}
            {!route.notFound && (
              <>
                {route.page === "overview" && <><OverviewPage navigate={navigate} notify={notify} /><RepairMetrics /></>}
                {route.page === "providers" && <ProvidersPage notify={notify} />}
                {route.page === "deal" && <DealScope.Provider value={true}><DealPage notify={notify} /></DealScope.Provider>}
                {route.page === "business" && <BusinessPage notify={notify} />}
                {route.page === "models" && <ModelsPage navigate={navigate} notify={notify} />}
                {route.page === "playground" && <PlaygroundPage navigate={navigate} notify={notify} />}
                {route.page === "requests" && <LogsPage />}
                {route.page === "connect" && (
                  <AccessPage
                    gatewayKey={gatewayKey}
                    onNewKey={setGatewayKey}
                    notify={notify}
                  />
                )}
                {route.page === "settings" && <SettingsPage notify={notify} />}
              </>
            )}
          </ErrorBoundary>
        </main>
      </div>

      {paletteOpen && <CommandPalette onGo={goTo} onClose={() => setPaletteOpen(false)} />}
      {shortcutsOpen && <ShortcutSheet onClose={() => setShortcutsOpen(false)} />}
      {gatewayKey && (
        <SecretReveal
          title="Save your gateway key"
          keyValue={gatewayKey}
          message="This is the only time the active key is displayed. Store it in your application secret manager."
          onClose={() => setGatewayKey("")}
          notify={notify}
        />
      )}
      {toastDock}
    </div>
  );
}

function OverviewPage({
  navigate,
  notify
}: {
  navigate: (page: Page, query?: Record<string, string>) => void;
  notify: (message: string, tone?: "success" | "danger") => void;
}) {
  type InspectTarget = { type: "provider" | "route" | "credential"; id: string };
  const [overview, setOverview] = useState<Overview | null>(null);
  const [error, setError] = useState("");
  // The range lives in the address bar, so "the last hour" is a link an operator
  // can send. Back returns to the range they were reading a moment ago, which the
  // old replaceState write silently refused to do.
  const [rangeParam, setRange] = useURLState("range");
  const range: Overview["range"] =
    rangeParam === "1h" || rangeParam === "24h" || rangeParam === "7d" || rangeParam === "all" ? rangeParam : "all";
  const [selected, setSelected] = useState<InspectTarget | null>(null);
  const [expandedProviders, setExpandedProviders] = useState<Set<string>>(() => new Set());
  const [inspectorOpen, setInspectorOpen] = useState(false);
  // Matches the stylesheet breakpoint where the inspector stops being a column
  // and starts covering the console.
  const inspectorFloating = useMediaQuery("(max-width: 1050px)");
  const [refreshing, setRefreshing] = useState(false);
  // Every request carries the generation the range was on when it left. The `all`
  // range is much slower than `1h`, so without this a stale reply lands after a
  // switch and the chart contradicts the highlighted button.
  const generation = useRef(0);
  const selectTarget = (target: InspectTarget) => {
    if (overview) {
      const providerID = overviewProviderIDForTarget(overview, target);
      if (providerID) {
        setExpandedProviders((current) => new Set(current).add(providerID));
      }
    }
    setSelected(target);
    setInspectorOpen(true);
  };
  const load = useCallback(async () => {
    const mine = ++generation.current;
    setError("");
    setRefreshing(true);
    try {
      const result = normalizeOverview(await api<Overview>(`/api/admin/overview?range=${range}`));
      if (mine !== generation.current) return;
      setOverview(result);
      setSelected((current) => current && overviewTargetExists(result, current) ? current : null);
      setExpandedProviders((current) => new Set([...current].filter((id) => result.providers.some((provider) => provider.id === id))));
    } catch (caught) {
      if (mine !== generation.current) return;
      setError(caught instanceof Error ? caught.message : "The gateway did not answer. It may still be starting up.");
    } finally {
      if (mine === generation.current) setRefreshing(false);
    }
  }, [range]);
  useEffect(() => {
    void load();
    const timer = window.setInterval(() => void load(), 10_000);
    return () => {
      window.clearInterval(timer);
      // Bumping on teardown discards whatever is still in flight for the range
      // being left behind, so it cannot land on the next one.
      generation.current += 1;
    };
  }, [load]);

  if (!overview && !error) return <PageSkeleton />;
  const selectedProvider = overview?.providers.find((provider) => (
    selected?.type === "provider"
      ? provider.id === selected.id
      : selected?.type === "route"
        ? overview.routes.find((route) => route.id === selected.id)?.provider_id === provider.id
        : overview.routes.some((route) => route.provider_id === provider.id && route.segments.some((segment) => segment.id === selected?.id))
  ));
  const selectedRoute = overview?.routes.find((route) => (
    selected?.type === "route"
      ? route.id === selected.id
      : selected?.type === "credential" && route.segments.some((segment) => segment.id === selected.id)
  ));
  const selectedCredential = selectedRoute?.segments.find((segment) => segment.id === selected?.id);
  return (
    <>
      {/* A first load that fails leaves nothing to show, and the command bar that
          holds Refresh lives inside the overview block below — so on that path the
          page used to be one sentence with no control on it at all. The other three
          list pages answer a dead first load with an empty state that carries the
          retry; this one now does the same, and keeps the inline notice for the case
          where a refresh failed but the last good numbers are still on screen. */}
      {!overview && error ? (
        <>
          <h1 className="sr-only">Gateway overview</h1>
          <EmptyState
            level={2}
            title="Overview could not be loaded"
            description={error}
            action={<Button onClick={() => void load()}><RefreshCw size={14} aria-hidden="true" /> Try again</Button>}
          />
        </>
      ) : error ? (
        <InlineNotice tone="danger">{error}</InlineNotice>
      ) : null}
      {overview && (
        <div className="ops-console">
          {/* Every other page opens with a PageHeader h1. This one opens straight
              into the command bar, so the heading that names the page is present
              but unstyled — without it the document starts at h2 and the page has
              no title to jump to. */}
          <h1 className="sr-only">Gateway overview</h1>
          <header className="ops-commandbar">
            <div className="ops-commandbar__identity">
              <span className={`gateway-pulse ${overview.summary.routes_ready === overview.summary.routes_total ? "" : "is-warning"}`} aria-hidden="true" />
              <span>
                <small>Unified gateway · {overview.summary.gateway_key_ready ? "authenticated" : "key missing"}</small>
                <code title={overview.base_url || `${location.origin}/v1`}>{overview.base_url || `${location.origin}/v1`}</code>
              </span>
              <button
                className="console-icon copy-base-url"
                aria-label="Copy unified base URL"
                onClick={() => {
                  void copyText(overview.base_url || `${location.origin}/v1`)
                    .then(() => notify("Base URL copied."))
                    .catch(() => notify(clipboardBlocked, "danger"));
                }}
              ><Clipboard size={14} aria-hidden="true" /><span>Copy</span></button>
            </div>
            <div className="ops-commandbar__actions">
              {/* A group of mutually exclusive choices, so it is announced as one
                  named control rather than four unrelated buttons. */}
              <div className="range-switcher" role="group" aria-label="Overview time range">
                {(["1h", "24h", "7d", "all"] as const).map((value) => (
                  <button
                    key={value}
                    className={range === value ? "is-active" : ""}
                    aria-pressed={range === value}
                    aria-label={rangeLabel(value)}
                    onClick={() => setRange(value)}
                  >{value}</button>
                ))}
              </div>
              <button className={`console-refresh ${refreshing ? "is-refreshing" : ""}`} onClick={() => void load()} aria-label={refreshing ? "Syncing the overview" : "Refresh the overview"}>
                <RefreshCw size={14} aria-hidden="true" /> {refreshing ? "Syncing" : "Refresh"}
              </button>
            </div>
          </header>

          <section className="status-ledger" aria-label={`${rangeLabel(range)} gateway status`}>
            <LedgerMetric label="Routes ready" value={`${overview.summary.routes_ready}/${overview.summary.routes_total}`} tone={overview.summary.routes_ready < overview.summary.routes_total ? "danger" : "healthy"} />
            <LedgerMetric label="API keys ready" value={`${overview.summary.keys_ready}/${overview.summary.keys_total}`} tone={overview.summary.keys_warning ? "warning" : "healthy"} />
            <LedgerMetric label="Requests" value={formatNumber(overview.summary.requests)} />
            <LedgerMetric label="Errors" value={`${formatNumber(overview.summary.errors)} · ${(overview.summary.error_rate * 100).toFixed(1)}%`} tone={overview.summary.errors ? "danger" : "default"} />
            <LedgerMetric label="P95 latency" value={`${formatNumber(overview.summary.latency_p95_ms)} ms`} />
            <LedgerMetric label="Tokens" value={formatCompact(overview.summary.tokens)} />
            <LedgerMetric label="Estimated cost" value={formatUSD(overview.summary.estimated_cost_usd)} />
            {/* Always the eighth cell. It used to appear the moment a key started
                tracking a balance, which re-flowed the seven metrics beside it and
                left "does Rotakey know my credit?" answered only by the ledger's
                width. Untracked is a state, so it is stated. */}
            <LedgerMetric
              label="Balance left"
              value={overview.summary.credit.tracked_keys > 0 ? formatUSD(overview.summary.credit.remaining_usd) : "Not tracked"}
              tone={overview.summary.credit.tracked_keys > 0 ? creditTone(overview.summary.credit) : "default"}
            />
          </section>

          <div className={`ops-console__workspace${selected ? " has-inspector" : ""}`}>
            {/* While the inspector floats over the console, the console behind it
                is inert — otherwise Tab leaves the drawer for controls it covers. */}
            <div className="ops-console__main" inert={inspectorFloating && inspectorOpen && Boolean(selected)}>
              <ModelUsageRanking routes={overview.routes} range={overview.range} />
              <div className="signal-grid">
                <SignalTimeline overview={overview} />
                <AttentionQueue
                  alerts={overview.alerts}
                  onSelect={(alert) => selectTarget({ type: alert.resource_type, id: alert.resource_id })}
                />
              </div>

              <section className="console-panel capacity-debugger">
                <ConsolePanelHeader
                  eyebrow="Provider capacity"
                  title="Providers and model routes"
                  detail={`Updated ${formatRelativeTime(overview.generated_at)}`}
                />
                {overview.routes.length === 0 ? (
                  <EmptyState
                    title="No model routes yet"
                    description="Add a provider, validate an API key, then select at least one upstream model."
                    action={<Button onClick={() => navigate("providers")}><Plus size={15} aria-hidden="true" /> Add first provider</Button>}
                  />
                ) : overview.providers.map((provider) => (
                  <ProviderCapacityGroup
                    key={provider.id}
                    provider={provider}
                    routes={overview.routes.filter((route) => route.provider_id === provider.id)}
                    selected={selected}
                    onSelect={selectTarget}
                    expanded={expandedProviders.has(provider.id)}
                    onToggle={() => setExpandedProviders((current) => {
                      const next = new Set(current);
                      if (next.has(provider.id)) next.delete(provider.id);
                      else next.add(provider.id);
                      return next;
                    })}
                  />
                ))}
              </section>

              <section className="console-panel failure-panel">
                <ConsolePanelHeader eyebrow="Request evidence" title="Recent failures" detail={`Selected range · ${rangeLabel(range)}`} />
                {overview.recent_failures.length === 0 ? (
                  <p className="console-empty">No failed requests in this range.</p>
                ) : (
                  <div className="failure-list">
                    {overview.recent_failures.map((failure) => (
                      <button
                        key={failure.request_id}
                        aria-label={`HTTP ${failure.status_code} on ${failure.model_alias} via ${failure.provider_name}, ${formatRelativeTime(failure.created_at)}. Open in request logs.`}
                        onClick={() => navigate("requests", { q: failure.request_id, status: String(failure.status_code) })}
                      >
                        <span className="failure-code" aria-hidden="true">{failure.status_code}</span>
                        <span aria-hidden="true"><code title={failure.model_alias}>{failure.model_alias}</code><small title={failure.error_code || failure.provider_name}>{failure.error_code || failure.provider_name}</small></span>
                        <span aria-hidden="true"><strong title={failure.credential_label || "No key"}>{failure.credential_label || "No key"}</strong><small>{failure.latency_ms} ms</small></span>
                        <time dateTime={failure.created_at} aria-hidden="true">{formatRelativeTime(failure.created_at)}</time>
                        <ChevronRight size={14} aria-hidden="true" />
                      </button>
                    ))}
                  </div>
                )}
              </section>
            </div>

            {selected && <OverviewInspector
              provider={selectedProvider}
              route={selectedRoute}
              credential={selectedCredential}
              open={inspectorOpen}
              onClose={() => {
                setInspectorOpen(false);
                setSelected(null);
              }}
              onSelectCredential={(id) => selectTarget({ type: "credential", id })}
              onTest={async () => {
                if (!selectedProvider) return;
                await testProvider(selectedProvider, notify);
                await load();
              }}
              onRecheck={async (credentialID) => {
                if (!selectedProvider) return;
                try {
                  const inspection = await api<{ valid: boolean; warning?: string; models: unknown[] }>(
                    `/api/admin/providers/${selectedProvider.id}/models/discover`,
                    { method: "POST", json: { credential_id: credentialID } }
                  );
                  notify(
                    inspection.valid ? `API key is valid · ${inspection.models.length} models visible.` : inspection.warning || keyCheckFailed,
                    inspection.valid ? "success" : "danger"
                  );
                  await load();
                } catch (caught) {
                  notify(errorMessage(caught), "danger");
                }
              }}
              navigate={navigate}
            />}
          </div>
        </div>
      )}
    </>
  );
}

function LedgerMetric({ label, value, tone = "default" }: { label: string; value: string; tone?: "default" | "healthy" | "warning" | "danger" }) {
  return <div className={`ledger-metric ledger-metric--${tone}`}><span>{label}</span><strong>{value}</strong></div>;
}

/** creditTone mirrors the backend's 20% low-balance threshold so a key the API
 * has already alerted on does not still read as healthy on the dashboard. */
function creditTone(credit: CreditTotals): "default" | "warning" | "danger" {
  if (credit.exhausted_keys > 0 || credit.remaining_usd <= 0) return "danger";
  if (credit.balance_usd > 0 && credit.remaining_usd / credit.balance_usd <= 0.2) return "warning";
  return "default";
}

/** segmentTrafficLabel answers "which key served how many calls, and what is left
 * on it" in one line. Empty when the key tracks no balance and served no traffic,
 * so the row falls back to its routing state. */
function segmentTrafficLabel(segment: Overview["routes"][number]["segments"][number]) {
  const credit = segment.credit;
  if (!credit) return "";
  const parts = [`${formatNumber(credit.requests ?? 0)} calls`, `${formatUSD(credit.remaining_usd)} left`];
  if ((credit.errors ?? 0) > 0) parts.push(`${formatNumber(credit.errors ?? 0)} failed`);
  return parts.join(" · ");
}

function ConsolePanelHeader({ eyebrow, title, detail }: { eyebrow: string; title: string; detail?: string }) {
  return (
    <header className="console-panel__header">
      <div><span>{eyebrow}</span><h2>{title}</h2></div>
      {/* The detail is the first thing to ellipsis when a panel narrows, so it
          keeps its full text on a title. */}
      {detail && <small title={detail}>{detail}</small>}
    </header>
  );
}

function SignalTimeline({ overview }: { overview: Overview }) {
  const chartWidth = 654;
  const chartHeight = 116;
  const requestValues = overview.series.map((point) => point.requests);
  const latencyValues = overview.series.map((point) => point.latency_p95_ms);
  const requestPath = timelinePath(requestValues, chartWidth, chartHeight);
  const latencyPath = timelinePath(latencyValues, chartWidth, chartHeight);
  const requestMax = Math.max(...requestValues, 0);
  const latencyMax = Math.max(...latencyValues, 0);
  const errorPoints = overview.series.map((point, index) => ({
    x: overview.series.length <= 1 ? 0 : (index / (overview.series.length - 1)) * chartWidth,
    active: point.errors > 0
  }));
  return (
    <section className="console-panel signal-panel">
      <ConsolePanelHeader eyebrow="Signal timeline" title={`Traffic · ${rangeLabel(overview.range)}`} detail={`P50 ${overview.summary.latency_p50_ms} ms`} />
      <div className="signal-chart">
        {/* A line chart has no text equivalent, so the label carries the shape of
            the data: the peaks and the number of buckets that saw errors. */}
        <svg viewBox="0 0 720 170" role="img" aria-label={`Requests and P95 latency over ${overview.range}. Peak ${formatNumber(requestMax)} requests per bucket, peak P95 ${formatLatency(latencyMax)}. ${errorPoints.filter((point) => point.active).length} of ${overview.series.length} buckets recorded errors.`}>
          <g className="signal-axis-labels">
            <text x="0" y="15">{formatCompact(requestMax)}</text><text x="28" y="127">0</text>
            <text x="672" y="15">{formatLatency(latencyMax)}</text><text x="688" y="127">0</text>
            <text x="46" y="158">{formatChartDate(overview.series[0]?.timestamp)}</text>
            <text x="620" y="158">{formatChartDate(overview.series.at(-1)?.timestamp)}</text>
          </g>
          <g transform="translate(46 12)"><g className="signal-gridlines">
            {[0, 29, 58, 87, 116].map((y) => <line key={y} x1="0" x2={chartWidth} y1={y} y2={y} />)}
          </g><path className="signal-path signal-path--latency" d={latencyPath} />
          <path className="signal-path signal-path--requests" d={requestPath} />
          {errorPoints.filter((point) => point.active).map((point) => <line className="signal-error-tick" key={point.x} x1={point.x} x2={point.x} y1="121" y2="130" />)}</g>
        </svg>
        <div className="signal-legend" aria-hidden="true">
          <span><i className="is-request" /> requests</span>
          <span><i className="is-latency" /> p95 latency</span>
          <span><i className="is-error" /> error bucket</span>
        </div>
      </div>
    </section>
  );
}

function ModelUsageRanking({ routes, range }: { routes: Overview["routes"]; range: Overview["range"] }) {
  const ranking = [...routes].filter((route) => route.requests > 0).sort((a, b) => b.estimated_cost_usd - a.estimated_cost_usd || b.tokens - a.tokens || b.requests - a.requests).slice(0, 6);
  return <section className="console-panel model-ranking"><ConsolePanelHeader eyebrow="Usage ledger" title="Model ranking" detail={`${rangeLabel(range)} · ranked by estimated cost`} />
    {/* Four columns of figures with a header row is a table, and it is read as one:
        without the roles a screen reader announces twenty-four loose numbers with
        no indication of which column any of them belongs to. Below 650px the table
        scrolls sideways inside the panel, and a scroll container that only a
        pointer can move is unreachable — tabIndex makes the arrow keys work. */}
    {ranking.length === 0 ? <p className="console-empty">No model usage in this range.</p> : <div className="model-ranking__table" role="table" aria-label={`Model usage ranked by estimated cost, ${rangeLabel(range)}`} tabIndex={0}><div className="model-ranking__head" role="row"><span role="columnheader">Model</span><span role="columnheader">Requests</span><span role="columnheader">Tokens</span><span role="columnheader">Cost</span></div>{ranking.map((route, index) => <div className="model-ranking__row" role="row" key={route.id}><strong role="rowheader"><i aria-hidden="true">{index + 1}</i><code title={route.alias}>{route.alias}</code></strong><span role="cell">{formatNumber(route.requests)}</span><span role="cell">{formatCompact(route.tokens)}</span><span role="cell">{formatUSD(route.estimated_cost_usd)}</span></div>)}</div>}
  </section>;
}

function AttentionQueue({ alerts, onSelect }: { alerts: Overview["alerts"]; onSelect: (alert: Overview["alerts"][number]) => void }) {
  // Six rows is what the panel holds without becoming the whole page. The heading
  // counts every alert, so a longer queue used to promise more than the list showed
  // and the rest could not be reached from here at all.
  const shown = 6;
  const [expanded, setExpanded] = useState(false);
  const visible = expanded ? alerts : alerts.slice(0, shown);
  const hidden = alerts.length - visible.length;
  return (
    <section className="console-panel attention-panel">
      <ConsolePanelHeader eyebrow="Attention queue" title={alerts.length ? `${alerts.length} need attention` : "All clear"} />
      {alerts.length === 0 ? (
        <div className="all-clear"><Check size={16} aria-hidden="true" /><span><strong>No intervention needed</strong><small>Routes and API keys are ready.</small></span></div>
      ) : (
        <div className="attention-list">
          {visible.map((alert) => (
            <button key={alert.id} className={`attention-item attention-item--${alert.severity}`} onClick={() => onSelect(alert)} aria-label={`${alert.severity === "critical" ? "Critical" : alert.severity === "warning" ? "Warning" : "Note"}: ${alert.title}. ${alert.detail}`}>
              <AlertTriangle size={14} aria-hidden="true" />
              {/* The row is one line by design and the detail is ellipsised, so the
                  full sentence is on the title as well — clicking opens it in the
                  inspector, but a sighted operator should not have to click to read
                  a sentence that is only a few characters too long. */}
              <span aria-hidden="true"><strong title={alert.title}>{alert.title}</strong><small title={alert.detail}>{alert.detail}</small></span>
              <ChevronRight size={13} aria-hidden="true" />
            </button>
          ))}
          {(hidden > 0 || expanded) && (
            <button type="button" className="link-button attention-more" onClick={() => setExpanded((current) => !current)}>
              {hidden > 0 ? `Show ${hidden} more` : `Show only the first ${shown}`}
            </button>
          )}
        </div>
      )}
    </section>
  );
}

function ProviderCapacityGroup({
  provider,
  routes,
  selected,
  onSelect,
  expanded,
  onToggle
}: {
  provider: Overview["providers"][number];
  routes: Overview["routes"];
  selected: { type: "provider" | "route" | "credential"; id: string } | null;
  onSelect: (target: { type: "provider" | "route" | "credential"; id: string }) => void;
  expanded: boolean;
  onToggle: () => void;
}) {
  return (
    <section className={`provider-debug-group${expanded ? " is-expanded" : ""}`}>
      <div className={`provider-debug-head ${selected?.type === "provider" && selected.id === provider.id ? "is-selected" : ""}`}>
        <button className="provider-debug-toggle" onClick={onToggle} aria-expanded={expanded} aria-controls={`provider-models-${provider.id}`}>
          <ChevronDown size={15} aria-hidden="true" />
          <StatusDot state={!provider.enabled ? "disabled" : provider.keys_ready ? "healthy" : "exhausted"} />
          <span><strong title={provider.name}>{provider.name}</strong><small title={`${provider.models_ready}/${provider.models_total} routes ready · ${provider.keys_ready}/${provider.keys_total} keys ready${provider.credit.tracked_keys > 0 ? ` · ${formatUSD(provider.credit.remaining_usd)} balance left` : ""}`}>{provider.models_ready}/{provider.models_total} routes ready · {provider.keys_ready}/{provider.keys_total} keys ready{provider.credit.tracked_keys > 0 ? ` · ${formatUSD(provider.credit.remaining_usd)} balance left` : ""}</small></span>
        </button>
        <div className="limit-preview">
          {capacityDimensions.map((dimension) => <LimitCell key={dimension} dimension={dimension} limit={provider.capacity[dimension]} />)}
        </div>
        <button className="provider-inspect" onClick={() => onSelect({ type: "provider", id: provider.id })} aria-label={`Inspect ${provider.name}`}>Inspect</button>
      </div>
      {/* The container is always in the document so aria-controls resolves. It
          used to be mounted only while expanded, which pointed the toggle at a
          missing ID — a screen reader announced a collapsed control with nothing
          to expand. The rows themselves stay unmounted until they are needed. */}
      <div className="route-debug-list" id={`provider-models-${provider.id}`} hidden={!expanded}>
        {expanded && <>
          <div className="route-debug-columns" aria-hidden="true">
            <span>Public alias</span><span>Traffic</span><span>Keys</span><span>Next key</span><span>Model override</span><span />
          </div>
          {routes.length ? routes.map((route) => (
            <RouteDebugRow key={route.id} route={route} selected={selected} onSelect={onSelect} />
          )) : <p className="provider-model-empty">No routes yet. Add one on the Model routes page.</p>}
        </>}
      </div>
    </section>
  );
}

/** One bucket's capacity, as the two strings every capacity readout needs: the
 *  sentence a screen reader or a title attribute gets, and the abbreviation that
 *  fits in a four-character cell. Both the overview's limit cells and the
 *  provider page's capacity strip render the same bucket, and they had drifted —
 *  an unknown remaining read "?" in one and "? / 400K" in the other. The compact
 *  form is unspaced because the narrower of the two cells ellipsises at about
 *  eight characters. */
function limitReading(limit?: { limit: number; remaining: number; unlimited: boolean; unknown: boolean }) {
  if (!limit) return { sentence: "no limit set", compact: "—" };
  if (limit.unlimited) return { sentence: "unlimited", compact: "∞" };
  if (limit.unknown) {
    return {
      sentence: `remaining unknown of ${formatNumber(limit.limit)}`,
      compact: `?/${formatCompact(limit.limit)}`
    };
  }
  return {
    sentence: `${formatNumber(limit.remaining)} of ${formatNumber(limit.limit)} left`,
    compact: `${formatCompact(limit.remaining)}/${formatCompact(limit.limit)}`
  };
}

function LimitCell({ dimension, limit }: { dimension: string; limit?: Overview["providers"][number]["capacity"][string] }) {
  const ratio = limit && !limit.unlimited && limit.limit > 0 ? limit.remaining / limit.limit : 1;
  const tone = limit?.unknown ? "unknown" : ratio <= 0 ? "critical" : ratio <= 0.2 ? "warning" : "healthy";
  // The cell is four characters wide by design, so the reading it abbreviates goes
  // on the title in full: "88K/400K" is a rounding of the number an operator is
  // about to make a capacity decision on.
  const reading = limitReading(limit);
  return (
    <span className={`limit-cell limit-cell--${tone}`} title={`${dimension.toUpperCase()} provider capacity: ${reading.sentence}`}>
      <small>{dimension}</small>
      <strong>{reading.compact}</strong>
    </span>
  );
}

function RouteDebugRow({
  route,
  selected,
  onSelect
}: {
  route: Overview["routes"][number];
  selected: { type: "provider" | "route" | "credential"; id: string } | null;
  onSelect: (target: { type: "provider" | "route" | "credential"; id: string }) => void;
}) {
  const state = !route.enabled
    ? "disabled"
    : route.healthy_credentials === 0
      ? "exhausted"
      : route.healthy_credentials < route.total_credentials
        ? "partial"
        : "healthy";
  const isSelected = selected?.type === "route" && selected.id === route.id
    || selected?.type === "credential" && route.segments.some((segment) => segment.id === selected.id);
  const modelBottleneck = formatModelBottleneck(route);
  // The column headings above this row are decorative, so the row states its own
  // figures: without this a screen reader reads five bare numbers in a row.
  const rowLabel = [
    route.alias,
    statusLabel(state),
    `${formatNumber(route.requests)} requests`,
    `${(route.error_rate * 100).toFixed(1)}% errors`,
    `${route.healthy_credentials} of ${route.total_credentials} keys ready`,
    route.next_credential_id ? `next key ${route.segments.find((segment) => segment.cursor)?.label ?? "unnamed"}` : "no key available",
    modelBottleneck === NO_MODEL_LIMIT ? "no model limit, the provider limit applies" : `model limit ${modelBottleneck}`
  ].join(" · ");
  return (
    <button
      className={`route-debug-row ${isSelected ? "is-selected" : ""}`}
      onClick={() => onSelect({ type: "route", id: route.id })}
      aria-current={isSelected}
      aria-label={rowLabel}
    >
      <span className="route-debug-row__identity" aria-hidden="true">
        <StatusDot state={state} />
        <span><code>{route.alias}</code><small>{route.upstream_model !== route.alias ? `Upstream · ${route.upstream_model}` : route.supports_responses ? "Chat + Responses" : "Chat Completions"}</small></span>
      </span>
      <span className="route-traffic" aria-hidden="true"><strong>{formatNumber(route.requests)}</strong><small>{(route.error_rate * 100).toFixed(1)}% err · {formatNumber(route.latency_p95_ms)} ms</small></span>
      <span className="route-key-count" aria-hidden="true"><strong>{route.healthy_credentials}/{route.total_credentials}</strong><small>ready</small></span>
      <span className="route-next-key" aria-hidden="true"><strong>{route.segments.find((segment) => segment.cursor)?.label || "—"}</strong><small>{route.next_credential_id ? "next" : "unavailable"}</small></span>
      <span className="route-bottleneck" aria-hidden="true"><strong>{modelBottleneck}</strong><small>{modelBottleneck === NO_MODEL_LIMIT ? "provider limit applies" : "model limit"}</small></span>
      <ChevronRight size={14} aria-hidden="true" />
    </button>
  );
}

function OverviewInspector({
  provider,
  route,
  credential,
  open,
  onClose,
  onSelectCredential,
  onTest,
  onRecheck,
  navigate
}: {
  provider?: Overview["providers"][number];
  route?: Overview["routes"][number];
  credential?: Overview["routes"][number]["segments"][number];
  open: boolean;
  onClose: () => void;
  onSelectCredential: (id: string) => void;
  onTest: () => Promise<void>;
  onRecheck: (id: string) => Promise<void>;
  navigate: (page: Page, query?: Record<string, string>) => void;
}) {
  const [busy, setBusy] = useState(false);
  // Below 1050px this stops being a pane beside the console and becomes a fixed
  // panel over it, so it takes focus, keeps Tab inside itself, closes on Escape
  // and hands focus back on close. The hook has to run before the empty-state
  // return so the hook order does not change with the selection.
  const drawer = useDrawerOverlay({ open, active: useMediaQuery("(max-width: 1050px)"), onClose });
  if (!provider && !route && !credential) {
    return <aside className={`overview-inspector is-empty${open ? " is-open" : ""}`}><CircleGauge size={20} aria-hidden="true" /><strong>Select a provider, route or key</strong><p>Inspect the next key, limiting bucket and reset without leaving Overview.</p></aside>;
  }
  return (
    <aside className={`overview-inspector${open ? " is-open" : ""}`} ref={drawer as React.Ref<HTMLElement>} tabIndex={-1}>
      <header>
        <div><span>{credential ? "API key" : route ? "Model route" : "Provider"}</span><h2>{credential?.label || route?.alias || provider?.name}</h2></div>
        <button className="console-icon inspector-close" onClick={onClose} aria-label="Close inspector"><X size={15} aria-hidden="true" /></button>
      </header>
      {route && (
        <div className="route-trace" aria-label="Selected route debugger trace">
          <TraceNode label="model" value={route.alias} />
          <ArrowRight size={15} aria-hidden="true" />
          <TraceNode label="provider" value={route.provider} />
          <ArrowRight size={15} aria-hidden="true" />
          <TraceNode label="next key" value={route.segments.find((segment) => segment.cursor)?.label || "none"} tone={!route.next_credential_id ? "danger" : "default"} />
          <ArrowRight size={15} aria-hidden="true" />
          <TraceNode label="limit" value={formatRouteBottleneck(route)} />
        </div>
      )}
      {credential && (
        <>
          {credential.validation_error && <InlineNotice tone="danger">{credential.validation_error}</InlineNotice>}
          {credential.credit?.exhausted && (
            <InlineNotice tone="danger">
              This key is out of balance, so the router skips it. Raise the balance per key on the provider page to bring it back.
            </InlineNotice>
          )}
          <div className="inspector-definition">
            <Definition label="Status" value={statusLabel(credential.status)} />
            <Definition label="Key ending" value={`•••• ${credential.secret_suffix}`} />
            <Definition label="Routing role" value={[credential.primary ? "Primary" : "", credential.cursor ? "next" : ""].filter(Boolean).join(" · ") || "fallback"} />
            <Definition label="Last checked" value={credential.last_validated_at ? formatRelativeTime(credential.last_validated_at) : "not recorded"} />
            <Definition
              label="Balance left"
              value={credential.credit ? formatUSD(credential.credit.remaining_usd) : "not tracked"}
            />
            <Definition label="Spent" value={credential.credit ? formatUSD(credential.credit.spent_usd) : "—"} />
            {credential.credit && (
              <>
                <Definition label="Calls on this key" value={formatNumber(credential.credit.requests ?? 0)} />
                <Definition label="Failed calls" value={formatNumber(credential.credit.errors ?? 0)} />
                <Definition label="Tokens on this key" value={formatCompact(credential.credit.tokens ?? 0)} />
              </>
            )}
          </div>
          <HeadroomReadout label="Request limit" headroom={credential.request_headroom} />
          <HeadroomReadout label="Token limit" headroom={credential.token_headroom} />
        </>
      )}
      {!credential && provider && !route && (
        <>
          <div className="inspector-definition">
            <Definition label="Routes ready" value={`${provider.models_ready}/${provider.models_total}`} />
            <Definition label="Keys ready" value={`${provider.keys_ready}/${provider.keys_total}`} />
            <Definition label="Key warnings" value={String(provider.keys_warning)} />
            <Definition label="Provider" value={provider.enabled ? "On" : "Off"} />
            <Definition
              label="Balance per key"
              value={provider.default_key_balance_usd == null ? "not tracked" : formatUSD(provider.default_key_balance_usd)}
            />
            {provider.credit.tracked_keys > 0 && (
              <>
                <Definition label="Balance left" value={formatUSD(provider.credit.remaining_usd)} />
                <Definition label="Spent" value={formatUSD(provider.credit.spent_usd)} />
                <Definition label="Keys out of balance" value={`${provider.credit.exhausted_keys}/${provider.credit.tracked_keys} tracked`} />
                {(provider.credit.unattributed_spent_usd ?? 0) > 0 && (
                  <Definition
                    label="Charged provider-wide"
                    value={formatUSD(provider.credit.unattributed_spent_usd ?? 0)}
                  />
                )}
              </>
            )}
          </div>
          {(provider.credit.unattributed_spent_usd ?? 0) > 0 && (
            <p className="inspector-note">
              Some requests ended before the gateway recorded which key served them. That spend comes off this
              provider's remaining balance instead of one key's, so the totals here can run ahead of the per-key figures.
            </p>
          )}
          <div className="inspector-limit-grid">
            {capacityDimensions.map((dimension) => <LimitCell key={dimension} dimension={dimension} limit={provider.capacity[dimension]} />)}
          </div>
        </>
      )}
      {route && !credential && (
        <>
          <div className="inspector-definition">
            <Definition label="Provider" value={route.provider} />
            <Definition label="Upstream model" value={route.upstream_model} mono />
            <Definition label="Keys ready" value={`${route.healthy_credentials}/${route.total_credentials}`} />
            <Definition label="Selected traffic" value={`${route.requests} requests`} />
            <Definition label="Error rate" value={`${(route.error_rate * 100).toFixed(1)}%`} />
            <Definition label="P95 latency" value={`${route.latency_p95_ms} ms`} />
          </div>
          <HeadroomReadout label="Next request bucket" headroom={route.next_request_headroom} />
          <HeadroomReadout label="Next token bucket" headroom={route.next_token_headroom} />
          <Rotor
            keys={route.segments}
            stalled={!route.next_credential_id}
            stalledNote="No key in this pool can serve the next request. Check the keys below."
          />
          <div className="inspector-key-list">
            <span>Key order</span>
            {route.segments.map((segment) => (
              <button key={segment.id} onClick={() => onSelectCredential(segment.id)} aria-label={`${segment.label}, ${segment.cursor ? "serves the next request" : statusLabel(segment.status)}${segmentTrafficLabel(segment) ? `, ${segmentTrafficLabel(segment)}` : ""}`}>
                <StatusDot state={segment.status} /><strong title={segment.label}>{segment.label}</strong><small title={segmentTrafficLabel(segment)}>{segmentTrafficLabel(segment) || (segment.cursor ? "next" : statusLabel(segment.status))}</small><ChevronRight size={13} aria-hidden="true" />
              </button>
            ))}
          </div>
        </>
      )}
      <div className="inspector-actions">
        {credential ? (
          <Button variant="quiet" disabled={busy} onClick={() => {
            setBusy(true);
            void onRecheck(credential.id).finally(() => setBusy(false));
          }}><RefreshCw size={14} aria-hidden="true" /> {busy ? "Checking…" : "Check key"}</Button>
        ) : provider ? (
          <Button variant="quiet" disabled={busy} onClick={() => {
            setBusy(true);
            void onTest().finally(() => setBusy(false));
          }}><Activity size={14} aria-hidden="true" /> {busy ? "Checking…" : "Check every key"}</Button>
        ) : null}
        {provider && <Button variant="quiet" onClick={() => navigate("providers", { provider: provider.id })}>Open provider</Button>}
        {route && <Button variant="quiet" onClick={() => navigate("providers", { provider: route.provider_id })}>Manage model limits</Button>}
        {route && <Button variant="quiet" onClick={() => navigate("requests", { q: route.alias })}>View route logs</Button>}
      </div>
    </aside>
  );
}

function TraceNode({ label, value, tone = "default" }: { label: string; value: string; tone?: "default" | "danger" }) {
  return <span className={`trace-node trace-node--${tone}`}><small>{label}</small><strong>{value}</strong></span>;
}

function Definition({ label, value, mono = false }: { label: string; value: string; mono?: boolean }) {
  // Two of these sit side by side in a narrow inspector and the value ellipsises
  // rather than widening the pane, so the full text stays on the title. A provider
  // name is the usual casualty: it is the one value an operator names themselves.
  return <div><span>{label}</span><strong className={mono ? "is-mono" : ""} title={value}>{value}</strong></div>;
}

function HeadroomReadout({ label, headroom }: { label: string; headroom?: Overview["routes"][number]["next_request_headroom"] }) {
  if (!headroom) {
    return <div className="headroom-readout is-unlimited"><span>{label}</span><strong>Unlimited</strong><small>No rate limit is set on this path.</small></div>;
  }
  const ratio = headroom.limit ? Math.max(0, Math.min(1, headroom.remaining / headroom.limit)) : 1;
  return (
    <div className={`headroom-readout ${ratio <= 0 ? "is-critical" : ratio <= 0.2 ? "is-warning" : ""}`}>
      <span>{label} · {limitScopeLabel(headroom.scope)}</span>
      <strong title={`${headroom.remaining.toLocaleString()} / ${headroom.limit.toLocaleString()} ${headroom.dimension.toUpperCase()}`}>{formatCompact(headroom.remaining)} / {formatCompact(headroom.limit)} {headroom.dimension}</strong>
      <div><i style={{ width: `${ratio * 100}%` }} /></div>
      <small>{headroom.reset_at ? <>Resets <LiveResetTime value={headroom.reset_at} /></> : "Per request limit"}</small>
    </div>
  );
}

function overviewTargetExists(overview: Overview, target: { type: "provider" | "route" | "credential"; id: string }) {
  if (target.type === "provider") return overview.providers.some((provider) => provider.id === target.id);
  if (target.type === "route") return overview.routes.some((route) => route.id === target.id);
  return overview.routes.some((route) => route.segments.some((segment) => segment.id === target.id));
}

function overviewProviderIDForTarget(overview: Overview, target: { type: "provider" | "route" | "credential"; id: string }) {
  if (target.type === "provider") return target.id;
  if (target.type === "route") return overview.routes.find((route) => route.id === target.id)?.provider_id;
  return overview.routes.find((route) => route.segments.some((segment) => segment.id === target.id))?.provider_id;
}

function timelinePath(values: number[], width: number, height: number) {
  if (values.length === 0) return "";
  const max = Math.max(...values, 1);
  return values.map((value, index) => {
    const x = values.length === 1 ? width / 2 : (index / (values.length - 1)) * width;
    const y = 8 + (height - 16) * (1 - value / max);
    return `${index ? "L" : "M"} ${x.toFixed(2)} ${y.toFixed(2)}`;
  }).join(" ");
}

/** Narrows away the nulls `filter(Boolean)` leaves behind in the type, so the
 *  headroom comparisons below read the fields directly instead of asserting. */
function isHeadroom(
  headroom: Overview["routes"][number]["next_request_headroom"]
): headroom is NonNullable<Overview["routes"][number]["next_request_headroom"]> {
  return Boolean(headroom);
}

/** Whichever bucket has the least room left as a share of its own limit is the one
 *  that will stop the next request, so that is the one worth showing. */
function tightestHeadroom(
  candidates: Array<NonNullable<Overview["routes"][number]["next_request_headroom"]>>
) {
  return candidates.reduce((tightest, candidate) => (
    candidate.remaining / Math.max(candidate.limit, 1) < tightest.remaining / Math.max(tightest.limit, 1)
      ? candidate
      : tightest
  ));
}

/** Shown where a route has no model-scoped bucket at all, so the provider's shared
 *  limit is the only thing governing it. */
const NO_MODEL_LIMIT = "No model limit";

function formatRouteBottleneck(route: Overview["routes"][number]) {
  const candidates = [route.next_request_headroom, route.next_token_headroom].filter(isHeadroom);
  if (!route.next_credential_id) return "no route";
  if (candidates.length === 0) return "unlimited";
  const tightest = tightestHeadroom(candidates);
  return `${formatCompact(tightest.remaining)}/${formatCompact(tightest.limit)} ${tightest.dimension}`;
}

function formatModelBottleneck(route: Overview["routes"][number]) {
  const candidates = [route.next_request_headroom, route.next_token_headroom]
    .filter(isHeadroom)
    .filter((headroom) => headroom.scope === "model");
  if (candidates.length === 0) return NO_MODEL_LIMIT;
  const tightest = tightestHeadroom(candidates);
  return `${formatCompact(tightest.remaining)}/${formatCompact(tightest.limit)} ${tightest.dimension}`;
}

function LiveResetTime({ value }: { value: string }) {
  const [now, setNow] = useState(Date.now());
  useEffect(() => {
    setNow(Date.now());
    const timer = window.setInterval(() => setNow(Date.now()), 1_000);
    return () => window.clearInterval(timer);
  }, [value]);
  return <time dateTime={value}>{formatResetTime(value, now)}</time>;
}

function DealPage({notify}: {notify: (message: string, tone?: "success" | "danger") => void}) {
  const [view,setView] = useURLState("view");
  return view === "requests"
    ? <LogsPage onBack={() => setView("")} />
    : <ProvidersPage notify={notify} onRequests={() => setView("requests")} />;
}

function ProvidersPage({ notify, onRequests }: { onRequests?: () => void; notify: (message: string, tone?: "success" | "danger") => void }) {
  const api = useProviderAPI();
  const ask = useConfirm();
  const listKeys = useListKeys();
  const [providers, setProviders] = useState<Provider[]>([]);
  const deal = useDeal();
  // The open provider is held in the address bar, so a reload or a link pasted to
  // someone else comes back to the same one.
  const [selectedID, setSelectedID] = useURLState("provider");
  const [loading, setLoading] = useState(true);
  const [error, setError] = useState("");
  const [openSection, setOpenSection] = useState<"models" | "credentials" | null>(null);
  const [providerInspectorOpen, setProviderInspectorOpen] = useState(false);
  // Below 900px the inspector is a fixed drawer over the provider list, so it
  // behaves like one for a keyboard too. Above it, nothing changes.
  const inspectorFloating = useMediaQuery("(max-width: 900px)");
  const providerDrawer = useDrawerOverlay({
    open: providerInspectorOpen,
    active: inspectorFloating,
    onClose: () => setProviderInspectorOpen(false)
  });
  const [testing, setTesting] = useState(false);
  const [deleting, setDeleting] = useState(false);
  const [query, setQuery] = useState("");
  const [pinningID, setPinningID] = useState("");
  const [togglingCredentialID, setTogglingCredentialID] = useState("");
  // The panel holds ids, not the records themselves. A snapshot taken when the
  // sheet opened went stale the moment the ten-second reload landed, so an edit
  // could be saved against limits or a label that had already changed upstream.
  const [panel, setPanel] = useState<
    null
    | { type: "wizard" }
    | { type: "provider"; providerID: string }
    | { type: "model"; providerID: string; modelID?: string }
    | { type: "import"; providerID: string }
    | { type: "credential"; providerID: string; credentialID?: string }
  >(null);
  // The ten-second refresh and an explicit one after a save overlap, and the two
  // are not guaranteed to land in the order they were sent. Without this, the
  // slower of the two wins: a provider deleted a moment ago comes back in the
  // list, and gets re-selected because it is still the id in the address bar.
  const generation = useRef(0);

  const load = useCallback(async () => {
    const mine = ++generation.current;
    setError("");
    try {
      const result = await api<{ providers: Provider[] }>("/api/admin/providers");
      if (mine !== generation.current) return;
      const normalized = normalizeProviders(result.providers);
      setProviders(normalized);
      setSelectedID((current) => normalized.some((provider) => provider.id === current) ? current : normalized[0]?.id || "", "replace");
    } catch (caught) {
      if (mine !== generation.current) return;
      setError(caught instanceof Error ? caught.message : "Providers could not be loaded.");
    } finally {
      if (mine === generation.current) setLoading(false);
    }
  }, [setSelectedID]);
  useEffect(() => {
    void load();
    const refresh = window.setInterval(() => void load(), 10_000);
    return () => window.clearInterval(refresh);
  }, [load]);

  const selected = providers.find((provider) => provider.id === selectedID);
  const visibleProviders = useMemo(() => {
    const needle = query.trim().toLowerCase();
    return providers.filter((provider) => !needle || [
      provider.name,
      provider.slug,
      provider.api_format,
      provider.base_url
    ].some((value) => value.toLowerCase().includes(needle)));
  }, [providers, query]);
  useTitleDetail(selected?.name ?? "");
  // Sheets read their provider out of the live list, so the ten-second reload
  // keeps them current instead of leaving them on a snapshot.
  const panelProvider = panel && panel.type !== "wizard"
    ? providers.find((provider) => provider.id === panel.providerID)
    : undefined;
  useEffect(() => setOpenSection(null), [selectedID]);
  const complete = (message: string) => {
    setPanel(null);
    notify(message);
    void load();
  };
  const setProviderPinned = async (provider: Provider) => {
    const pinned = !provider.pinned;
    setPinningID(provider.id);
    setProviders((current) => [...current.map((item) => item.id === provider.id ? { ...item, pinned } : item)]
      .sort((left, right) => Number(right.pinned) - Number(left.pinned) || left.created_at.localeCompare(right.created_at) || left.id.localeCompare(right.id)));
    try {
      await api(`/api/admin/providers/${provider.id}/pin`, { method: "PUT", json: { pinned } });
      notify(`${provider.name} ${pinned ? "pinned to the top" : "unpinned"}.`);
    } catch (caught) {
      setProviders((current) => [...current.map((item) => item.id === provider.id ? { ...item, pinned: provider.pinned } : item)]
        .sort((left, right) => Number(right.pinned) - Number(left.pinned) || left.created_at.localeCompare(right.created_at) || left.id.localeCompare(right.id)));
      notify(errorMessage(caught), "danger");
    } finally {
      setPinningID("");
    }
  };
  const setCredentialEnabled = async (credential: Credential) => {
    const enabled = !credential.enabled;
    setTogglingCredentialID(credential.id);
    setProviders((current) => current.map((provider) => ({
      ...provider,
      credentials: provider.credentials.map((item) => item.id === credential.id
        ? { ...item, enabled, status: enabled ? "healthy" : "disabled", cooldown_until: undefined, validation_error: "" }
        : item)
    })));
    try {
      await api(`/api/admin/credentials/${credential.id}/enabled`, { method: "PUT", json: { enabled } });
      notify(`${credential.label} ${enabled ? "enabled" : "disabled"}.`);
      void load();
    } catch (caught) {
      notify(errorMessage(caught), "danger");
      void load();
    } finally {
      setTogglingCredentialID("");
    }
  };

  // A panel holds ids, and the ten-second reload can find that one of them is gone
  // — someone deleted the provider in another tab, or a key was revoked upstream.
  // The panel used to just disappear mid-edit. Worse, a credential id that stopped
  // resolving left the panel mounted in "Add API key" mode with the operator's
  // fields still filled in, so the next Save was a POST that created a second key
  // instead of a PUT that updated the first. Now the panel closes and says which
  // record went away.
  const missingRecord = (() => {
    if (loading || !panel || panel.type === "wizard") return null;
    const owner = providers.find((provider) => provider.id === panel.providerID);
    if (!owner) return "provider";
    if (panel.type === "credential" && panel.credentialID
      && !owner.credentials.some((credential) => credential.id === panel.credentialID)) return "credential";
    if (panel.type === "model" && panel.modelID
      && !owner.models.some((model) => model.id === panel.modelID)) return "model";
    return null;
  })();
  useEffect(() => {
    if (!missingRecord) return;
    setPanel(null);
    notify(
      missingRecord === "provider"
        ? "That provider is no longer here, so the panel closed. Anything unsaved in it was not applied."
        : missingRecord === "credential"
          ? "That API key is no longer here, so the panel closed. Anything unsaved in it was not applied."
          : "That model route is no longer here, so the panel closed. Anything unsaved in it was not applied.",
      "danger"
    );
  }, [missingRecord, notify]);

  return (
    <div className="resource-page provider-page">
      <PageHeader
        eyebrow="Upstream setup"
        title={deal ? "Deal" : "Providers"}
        description={deal ? "Use the Deal key on /v1 for discounted models. Set rates inside each provider." : "Setup stays provider-wise. Every application still calls one model-wise gateway."}
        actions={<div className="button-row">{deal && <><Button variant="quiet" onClick={onRequests}>Requests</Button><DealAccess notify={notify} /></>}<Button onClick={() => setPanel({ type: "wizard" })}><Plus size={15} aria-hidden="true" /> Add provider</Button></div>}
      />
      {/* On a failed first load the empty state below already carries the message
          and the retry, so the banner would say the same thing twice. It appears
          only when a refresh fails over a list that is still on screen. */}
      {error && providers.length > 0 && (
        <InlineNotice tone="danger">
          {error}{" "}
          <button type="button" className="link-button" onClick={() => void load()}>Try again</button>
        </InlineNotice>
      )}
      {loading ? <PageSkeleton /> : error && providers.length === 0 ? (
        <EmptyState
          level={2}
          title="Providers could not be loaded"
          description={error}
          action={<Button onClick={() => void load()}><RefreshCw size={14} aria-hidden="true" /> Try again</Button>}
        />
      ) : providers.length === 0 ? (
        <EmptyState
          level={2}
          title="Connect the first upstream"
          description="You will define its base URL, model aliases, API keys and limits before enabling traffic."
          action={<Button onClick={() => setPanel({ type: "wizard" })}><Plus size={15} aria-hidden="true" /> Add provider</Button>}
        />
      ) : (
        <div className="resource-layout">
          {/* The list is inert while the drawer covers it, for the same reason the
              nav drawer makes the page behind it inert. */}
          <section className="resource-list provider-list" aria-label="Providers" inert={inspectorFloating && providerInspectorOpen && Boolean(selected)} onKeyDown={listKeys}>
            <label className="provider-search">
              <Search size={15} aria-hidden="true" />
              <input value={query} onChange={(event) => setQuery(event.target.value)} placeholder="Search providers" aria-label="Search providers" />
              {query && <button type="button" onClick={() => setQuery("")} aria-label="Clear provider search"><X size={14} aria-hidden="true" /></button>}
            </label>
            {visibleProviders.map((provider) => {
              const healthy = provider.credentials.filter((credential) => credentialPoolState(credential) === "healthy").length;
              return (
                <div className={`provider-list-entry ${provider.pinned ? "is-pinned" : ""}`} key={provider.id}>
                  <button
                    data-row
                    className={`resource-item ${selectedID === provider.id ? "is-selected" : ""}`}
                    aria-current={selectedID === provider.id}
                    onClick={() => { setSelectedID(provider.id); setProviderInspectorOpen(true); }}
                  >
                    <StatusDot state={!provider.enabled ? "disabled" : healthy ? "healthy" : "exhausted"} />
                    <span><strong title={provider.name}>{provider.name} <em className={`protocol-badge is-${provider.api_format}`}>{provider.api_format === "anthropic" ? "Anthropic" : "OpenAI"}</em></strong><small title={provider.base_url}>{provider.base_url}</small></span>
                    <span className="resource-item__count">{provider.models.length} model{provider.models.length === 1 ? "" : "s"}</span>
                    <ChevronRight size={15} aria-hidden="true" />
                  </button>
                  <button
                    type="button"
                    className="provider-pin"
                    aria-label={`${provider.pinned ? "Unpin" : "Pin"} ${provider.name}`}
                    title={provider.pinned ? "Unpin provider" : "Pin provider to top"}
                    disabled={pinningID === provider.id}
                    onClick={() => void setProviderPinned(provider)}
                  ><Pin size={15} aria-hidden="true" /></button>
                </div>
              );
            })}
            {visibleProviders.length === 0 && <div className="provider-search-empty"><Search size={18} aria-hidden="true" /><strong>No providers found</strong><small>Try a name, identifier, protocol or URL.</small></div>}
          </section>
          {selected && (
            <section className={`resource-inspector${providerInspectorOpen ? " is-open" : ""}`} ref={providerDrawer as React.Ref<HTMLElement>} tabIndex={-1}>
              {!selected.enabled && (
                <InlineNotice tone="danger">
                  This provider is turned off. Its routes are excluded from every request until it is turned back on.
                </InlineNotice>
              )}
              <UnusableKeysNotice
                provider={selected}
                notify={notify}
                onDone={() => void load()}
              />
              <div className="inspector-header">
                <div>
                  <p className="eyebrow">{selected.api_format === "anthropic" ? "Anthropic Messages upstream" : selected.inference_endpoint === "responses" ? "OpenAI Responses upstream" : selected.inference_endpoint === "chat" ? "OpenAI Chat Completions upstream" : "OpenAI-compatible upstream"}</p>
                  <h2>{selected.name}</h2>
                  <code>{selected.base_url}</code>
                  {selected.alternative_provider_id && <p>Alternative: {providers.find((item) => item.id === selected.alternative_provider_id)?.name || "Unavailable"} · only on failure or rate limit</p>}
                  {providers.some((item) => item.alternative_provider_id === selected.id) && <p>Backup only · reserved for {providers.filter((item) => item.alternative_provider_id === selected.id).map((item) => item.name).join(", ")}</p>}
                </div>
                <div className="button-row">
                  <button className="console-icon resource-inspector-close" onClick={() => setProviderInspectorOpen(false)} aria-label="Close provider inspector"><X size={15} aria-hidden="true" /></button>
                  <ProviderPowerButton provider={selected} onDone={complete} notify={notify} />
                  <Button
                    variant="quiet"
                    disabled={testing}
                    onClick={() => {
                      setTesting(true);
                      void testProvider(selected, notify, api).finally(() => setTesting(false));
                    }}
                  ><Activity size={15} aria-hidden="true" /> {testing ? "Checking…" : "Check every key"}</Button>
                  <Button variant="quiet" onClick={() => setPanel({ type: "provider", providerID: selected.id })}>Edit</Button>
                  <Button
                    variant="danger"
                    disabled={deleting}
                    aria-label={`Delete provider ${selected.name}`}
                    onClick={() => {
                      void (async () => {
                        // Naming what goes with it: the routes are the aliases callers
                        // send, and deleting them breaks those callers immediately.
                        const routes = `${selected.models.length} model route${selected.models.length === 1 ? "" : "s"}`;
                        const keys = `${selected.credentials.length} API key${selected.credentials.length === 1 ? "" : "s"}`;
                        const confirmed = await ask({
                          title: `Delete ${selected.name}?`,
                          body: `Its ${routes} and ${keys} are removed with it. Requests to those aliases start failing at once, and this cannot be undone.`,
                          confirmLabel: "Delete provider",
                          detail: selected.models.length
                            ? selected.models.map((model) => model.public_alias).join("\n")
                            : undefined
                        });
                        if (!confirmed) return;
                        setDeleting(true);
                        try {
                          await api<void>(`/api/admin/providers/${selected.id}`, { method: "DELETE" });
                          complete(`${selected.name} deleted.`);
                        } catch (caught) {
                          notify(errorMessage(caught), "danger");
                        } finally {
                          setDeleting(false);
                        }
                      })();
                    }}
                  ><Trash2 size={14} aria-hidden="true" /> {deleting ? "Deleting…" : "Delete"}</Button>
                </div>
              </div>
              <div className="inspector-stats">
                <span><strong>{selected.models.length}</strong> model route{selected.models.length === 1 ? "" : "s"}</span>
                <span><strong>{selected.credentials.length}</strong> API key{selected.credentials.length === 1 ? "" : "s"}</span>
                <span><strong>{selected.timeout_seconds}s</strong> timeout</span>
                <ProviderCreditStat provider={selected} />
                <span><strong>{selected.running_requests ?? 0} / {selected.max_concurrent_requests || "Unlimited"}</strong> running</span>
                <span><strong>{selected.queued_requests ?? 0}</strong> queued</span>
              </div>
              <ProviderCapacityStrip provider={selected} />
              {deal && selected.models.length > 0 && <DealRates key={selected.id} provider={selected} onRefresh={() => void load()} notify={notify} />}
              <Rotor
                keys={selected.credentials.map((credential) => ({
                  id: credential.id,
                  status: credentialPoolState(credential)
                }))}
                stalled={selected.credentials.length > 0 && !selected.credentials.some((credential) => credentialPoolState(credential) === "healthy")}
                stalledNote="No key on this provider can serve a request. Open the marked keys below."
              />
              <ResourceDisclosure
                title="Model routes"
                description="Load the provider model catalog, select routes, or add one manually."
                summary={`${selected.models.length} route${selected.models.length === 1 ? "" : "s"}`}
                open={openSection === "models"}
                onToggle={() => setOpenSection((current) => current === "models" ? null : "models")}
                action={(
                  <div className="button-row">
                    <Button variant="quiet" onClick={() => setPanel({ type: "import", providerID: selected.id })}><RefreshCw size={14} aria-hidden="true" /> Load models</Button>
                    <Button variant="quiet" onClick={() => setPanel({ type: "model", providerID: selected.id })}><Plus size={14} aria-hidden="true" /> Add route by hand</Button>
                  </div>
                )}
              >
                {selected.models.length === 0 ? (
                  <p className="inline-empty">No routes yet. Load models, or add one route by hand.</p>
                ) : (
                  <div className="dense-table">
                    {selected.models.map((model) => (
                      <button
                        key={model.id}
                        className="dense-row"
                        aria-label={`Edit route ${model.public_alias}, ${model.enabled ? "on" : "off"}, sent upstream as ${model.upstream_model}`}
                        onClick={() => setPanel({ type: "model", providerID: selected.id, modelID: model.id })}
                      >
                        <StatusDot state={model.enabled ? "healthy" : "disabled"} />
                        <span><code>{model.public_alias}</code><small>→ {model.upstream_model}</small></span>
                        <span>
                          {model.supports_embeddings ? "Embeddings" : model.supports_responses ? "Responses native" : "Responses translated"}
                          {!model.supports_embeddings && model.supports_messages ? " · Messages" : ""}
                          {model.strip_parameters.length > 0 ? ` · removes ${model.strip_parameters.join(", ")}` : ""}
                        </span>
                        <ChevronRight size={14} aria-hidden="true" />
                      </button>
                    ))}
                  </div>
                )}
              </ResourceDisclosure>
              <ResourceDisclosure
                title="API keys"
                description="A primary key is tried first. Without one, healthy keys use balanced round-robin."
                summary={`${selected.credentials.filter((item) => credentialPoolState(item) === "healthy").length}/${selected.credentials.length} keys ready`}
                open={openSection === "credentials"}
                onToggle={() => setOpenSection((current) => current === "credentials" ? null : "credentials")}
                action={<Button variant="quiet" onClick={() => setPanel({ type: "credential", providerID: selected.id })}><Plus size={14} aria-hidden="true" /> Add API keys</Button>}
              >
                {selected.credentials.length === 0 ? (
                  <p className="inline-empty">No API keys yet. Add one to start routing traffic here.</p>
                ) : (
                  <div className="dense-table">
                    {selected.credentials.map((credential) => (
                      <div className="credential-dense-row" key={credential.id}>
                        <button
                          className={`dense-row ${credential.validation_error ? "has-warning" : ""}`}
                          aria-label={`Edit API key ${credential.label}, ${credential.validation_error || statusLabel(credentialPoolState(credential))}`}
                          onClick={() => setPanel({ type: "credential", providerID: selected.id, credentialID: credential.id })}
                        >
                          <StatusDot state={credentialPoolState(credential)} />
                          <span>
                            <strong title={credential.label}>{credential.label}</strong>
                            <small title={credential.validation_error ? credential.validation_error : `${credential.is_primary ? "Primary · " : ""}•••• ${credential.secret_suffix}${credentialBalanceNote(credential)}`}>
                              {credential.validation_error
                                ? credential.validation_error
                                : `${credential.is_primary ? "Primary · " : ""}•••• ${credential.secret_suffix}${credentialBalanceNote(credential)}`}
                            </small>
                          </span>
                          <LimitSummary policy={credential.limits} />
                          <ChevronRight size={14} aria-hidden="true" />
                        </button>
                        <button
                          type="button"
                          className={`credential-power ${credential.enabled ? "is-on" : ""}`}
                          disabled={togglingCredentialID === credential.id}
                          aria-pressed={credential.enabled}
                          aria-label={`${credential.enabled ? "Disable" : "Enable"} API key ${credential.label}`}
                          title={`${credential.enabled ? "Disable" : "Enable"} this API key`}
                          onClick={() => void setCredentialEnabled(credential)}
                        ><Power size={14} aria-hidden="true" /> {credential.enabled ? "On" : "Off"}</button>
                      </div>
                    ))}
                  </div>
                )}
              </ResourceDisclosure>
            </section>
          )}
        </div>
      )}
      {panel?.type === "wizard" && <ProviderWizard providers={providers} onClose={() => setPanel(null)} onComplete={complete} />}
      {/* `missingRecord` gates all four so the panel is never rendered against a
          record that has gone: one render in add-mode with the edit fields still
          filled is enough to turn the next Save into a duplicate. */}
      {panelProvider && !missingRecord && panel?.type === "provider" && <ProviderForm provider={panelProvider} providers={providers} onClose={() => setPanel(null)} onComplete={complete} notify={notify} />}
      {/* The same sheet Models opens, with the provider fixed: adding a route while
          looking at the provider that serves it is a reasonable moment to do it,
          but there is no second implementation of it any more. */}
      {panelProvider && !missingRecord && panel?.type === "model" && <RouteSheet providers={[panelProvider]} providerID={panelProvider.id} route={panelProvider.models.find((model) => model.id === panel.modelID)} onClose={() => setPanel(null)} onComplete={complete} notify={notify} />}
      {panelProvider && !missingRecord && panel?.type === "import" && <ModelImportForm provider={panelProvider} knownRoutes={providers.flatMap((provider) => provider.models)} onClose={() => setPanel(null)} onComplete={complete} notify={notify} />}
      {panelProvider && !missingRecord && panel?.type === "credential" && (panel.credentialID
        ? <CredentialForm provider={panelProvider} knownRoutes={providers.flatMap((provider) => provider.models)} credential={panelProvider.credentials.find((credential) => credential.id === panel.credentialID)} onClose={() => setPanel(null)} onComplete={complete} onRefresh={() => void load()} notify={notify} />
        : <CredentialBatchForm provider={panelProvider} onClose={() => setPanel(null)} onComplete={complete} onRefresh={() => void load()} notify={notify} />)}
    </div>
  );
}

function ResourceDisclosure({
  title,
  description,
  summary,
  action,
  open,
  onToggle,
  children
}: {
  title: string;
  description: string;
  summary: string;
  action: React.ReactNode;
  open: boolean;
  onToggle: () => void;
  children: React.ReactNode;
}) {
  return (
    <section className={`resource-disclosure${open ? " is-open" : ""}`}>
      <header>
        <button type="button" className="resource-disclosure__toggle" onClick={onToggle} aria-expanded={open}>
          <ChevronDown size={15} aria-hidden="true" />
          <span><strong>{title}</strong><small>{description}</small></span>
          <code>{summary}</code>
        </button>
        <div className="resource-disclosure__actions">{action}</div>
      </header>
      {open && <div className="resource-disclosure__body">{children}</div>}
    </section>
  );
}

/** The limits on a key, short enough to sit at the end of its row.
 *
 *  It used to build the summary itself, from `Object.entries`, which put the seven
 *  dimensions in whatever order the object happened to carry them and printed the
 *  raw figures without separators — "TPM 400000". Both come from `lib/copy` now,
 *  in the console's one order, and the full text with every acronym spelled out
 *  goes on the title, because "RPM" is three letters read aloud. */
function LimitSummary({ policy }: { policy: RatePolicy }) {
  const summary = rateSummary(policy);
  if (summary === "") return <span className="muted">No limits</span>;
  return <span className="mono-summary" title={rateSummaryFull(policy)}>{summary}</span>;
}

/** ProviderCreditStat reports what is left across the account rather than what was
 * loaded, and stays silent when no key on the provider tracks a balance. Spend the
 * gateway could not pin on one key still comes off the figure, because the operator
 * needs the number they can actually spend. */
function ProviderCreditStat({ provider }: { provider: Provider }) {
  const tracked = provider.credentials.filter((credential) => credential.balance_usd !== null && credential.balance_usd !== undefined);
  if (!tracked.length) return null;
  const remaining = Math.max(0, tracked.reduce(
    (total, credential) => total + Math.max(0, (credential.balance_usd ?? 0) - credential.balance_spent_usd), 0
  ) - safeNumber(provider.balance_spent_usd));
  const exhausted = tracked.filter((credential) => (credential.balance_usd ?? 0) - credential.balance_spent_usd <= 0).length;
  return (
    <span title={exhausted ? `${exhausted} of ${tracked.length} tracked keys are out of balance and are skipped.` : `Across ${tracked.length} tracked key${tracked.length === 1 ? "" : "s"}.`}>
      <strong>{formatUSD(remaining)}</strong> balance left{exhausted ? ` · ${exhausted} key${exhausted === 1 ? "" : "s"} out of balance` : ""}
    </span>
  );
}

function ProviderCapacityStrip({ provider }: { provider: Provider }) {
  const capacity = provider.capacity;
  return (
    <section className="pool-capacity" aria-label={`${provider.name} API key pool capacity`}>
      <header>
        <div>
          <p className="eyebrow">Combined key limits</p>
          <h3>Total provider capacity</h3>
        </div>
        <span>{capacity?.ready_keys ?? 0}/{capacity?.total_keys ?? provider.credentials.length} keys ready</span>
      </header>
      {/* Seven label-and-value pairs, read as a list so the count is announced and
          each cell states its bucket in words rather than as three letters. */}
      <div className="pool-capacity__limits" role="list">
        {capacityDimensions.map((dimension) => {
          const limit = capacity?.limits?.[dimension];
          const reading = limitReading(limit);
          return (
            <div
              key={dimension}
              role="listitem"
              /* The figure ellipsises inside a seventh of the strip, so the full
                 reading stays reachable by pointer as well as by screen reader. */
              title={`${dimension.toUpperCase()}: ${reading.sentence}`}
              aria-label={`${dimensionNames[dimension]}: ${reading.sentence}`}
            >
              <span aria-hidden="true">{dimension.toUpperCase()}</span>
              <strong aria-hidden="true">{reading.compact}</strong>
              <small aria-hidden="true">{dimension === "tpr" ? "max / request" : limit?.unlimited ? "unlimited" : "remaining / total"}</small>
            </div>
          );
        })}
      </div>
      <p>Shared limits from every ready API key are combined. Usage lowers remaining capacity; adding or removing a key recalculates the total.</p>
    </section>
  );
}

// ProviderPowerButton turns a provider's traffic off without opening the edit
// form. Disabling is the safe response to a broken upstream, so it must not
// depend on the rest of the form validating or on the base URL re-check.
function ProviderPowerButton({
  provider,
  onDone,
  notify
}: {
  provider: Provider;
  onDone: (message: string) => void;
  notify: (message: string, tone?: "success" | "danger") => void;
}) {
  const api = useProviderAPI();
  const ask = useConfirm();
  const [busy, setBusy] = useState(false);
  const turningOff = provider.enabled;

  const apply = async () => {
    setBusy(true);
    try {
      const result = await api<ProviderStateResult>(`/api/admin/providers/${provider.id}/state`, {
        method: "PUT",
        json: { enabled: !turningOff }
      });
      // The warnings describe live traffic that just stopped, so they are shown
      // as the notification rather than folded into a success line.
      if (result.warnings.length > 0) {
        result.warnings.forEach((warning) => notify(warning, "danger"));
        onDone(`${provider.name} turned off.`);
        return;
      }
      onDone(turningOff
        ? `${provider.name} turned off. Its routes stop receiving traffic.`
        : `${provider.name} turned on.`);
    } catch (caught) {
      notify(errorMessage(caught), "danger");
    } finally {
      setBusy(false);
    }
  };

  return (
    <Button
      variant="quiet"
      disabled={busy}
      aria-label={`${turningOff ? "Turn off" : "Turn on"} provider ${provider.name}`}
      onClick={() => {
        void (async () => {
          // Turning off stops real traffic, so it is confirmed; turning on only
          // adds capacity and needs no prompt.
          if (turningOff) {
            const confirmed = await ask({
              title: `Turn off ${provider.name}?`,
              body: "Its model routes stop receiving traffic until it is turned back on. Nothing is deleted.",
              confirmLabel: "Turn off provider"
            });
            if (!confirmed) return;
          }
          await apply();
        })();
      }}
    >
      <Power size={14} aria-hidden="true" /> {busy ? "Saving…" : turningOff ? "Turn off" : "Turn on"}
    </Button>
  );
}

/** UnusableKeysNotice is the provider inspector's account of keys that cannot
 *  serve, and the one place they can be cleared.
 *
 *  It splits two things the old banner ran together. A quarantined or spent key is
 *  not carrying traffic and there is an action to take, so it is stated plainly and
 *  offered a delete. A key that merely carries a validation note still routes, so it
 *  gets a quieter line: wording that as failure taught the operator to ignore both. */
function UnusableKeysNotice({
  provider,
  notify,
  onDone
}: {
  provider: Provider;
  notify: (message: string, tone?: "success" | "danger") => void;
  onDone: () => void;
}) {
  const api = useProviderAPI();
  const ask = useConfirm();
  // Its own flag, not the inspector's provider-level `deleting`: the two buttons
  // sit side by side and sharing one would disable the wrong control.
  const [deletingUnusable, setDeletingUnusable] = useState(false);
  const unusable = provider.credentials.filter(isUnusableKey);
  // A key that is both quarantined and merely noted is already counted above, so
  // this line only speaks for keys whose sole signal is the note.
  const noted = provider.credentials.filter(
    (credential) => credential.validation_error && !isUnusableKey(credential)
  );
  if (unusable.length === 0 && noted.length === 0) return null;
  const many = unusable.length !== 1;

  const remove = async () => {
    const confirmed = await ask({
      title: `Delete ${unusable.length} unusable API key${many ? "s" : ""}?`,
      body: `${many ? "They are" : "It is"} removed from ${provider.name} permanently. `
        + `${many ? "Their" : "Its"} spend history stays in the request log, and this cannot be undone.`,
      confirmLabel: `Delete ${unusable.length} key${many ? "s" : ""}`,
      detail: unusable.map((credential) => `${credential.label} · ${unusableKeyReason(credential)}`).join("\n")
    });
    if (!confirmed) return;
    setDeletingUnusable(true);
    try {
      const result = await api<{
        deleted: { id: string; label: string }[];
        skipped: { id: string; label: string; reason: string }[];
        remaining: number;
      }>(`/api/admin/providers/${provider.id}/credentials/delete-unusable`, {
        method: "POST",
        json: { credential_ids: unusable.map((credential) => credential.id) }
      });
      // Partial outcomes are the normal case here — a key pinned to an Anthropic
      // file cannot be deleted — so the toast reports what was kept and why.
      const kept = result.skipped.length
        ? ` · ${result.skipped.length} kept: ${result.skipped.map((entry) => entry.reason).join("; ")}.`
        : "";
      const empty = result.remaining === 0
        ? " This provider now has no API key, so its routes answer 503 until you add one."
        : "";
      notify(
        `${result.deleted.length} API key${result.deleted.length === 1 ? "" : "s"} deleted.${kept}${empty}`,
        result.skipped.length || result.remaining === 0 ? "danger" : "success"
      );
      onDone();
    } catch (caught) {
      notify(errorMessage(caught), "danger");
    } finally {
      setDeletingUnusable(false);
    }
  };

  return (
    <>
      {unusable.length > 0 && (
        <InlineNotice tone="danger">
          <span className="notice-line">
            <span>
              {unusable.length} API key{many ? "s" : ""} cannot serve requests.
              {" "}Replace {many ? "them" : "it"}, or delete {many ? "them" : "it"} here.
            </span>
            <Button
              variant="danger"
              disabled={deletingUnusable}
              aria-label={`Delete ${unusable.length} unusable API key${many ? "s" : ""} on ${provider.name}`}
              onClick={() => void remove()}
            >
              <Trash2 size={14} aria-hidden="true" />
              {deletingUnusable ? "Deleting…" : `Delete ${unusable.length} unusable key${many ? "s" : ""}`}
            </Button>
          </span>
        </InlineNotice>
      )}
      {noted.length > 0 && (
        <InlineNotice tone="warning">
          {noted.length === 1
            ? `1 API key was saved without a successful check. It still receives traffic — open it to check it again.`
            : `${noted.length} API keys were saved without a successful check. They still receive traffic — open each one to check it again.`}
        </InlineNotice>
      )}
    </>
  );
}

async function testProvider(provider: Pick<Provider, "id">, notify: (message: string, tone?: "success" | "danger") => void, request = api) {
  try {
    const result = await request<{ ok: boolean; valid: number; total: number }>(`/api/admin/providers/${provider.id}/test`, { method: "POST" });
    notify(
      result.ok ? `${result.valid} of ${result.total} API keys passed the check.` : `${result.total - result.valid} of ${result.total} API keys need attention.`,
      result.ok ? "success" : "danger"
    );
  } catch (caught) {
    notify(errorMessage(caught), "danger");
  }
}

function ProviderWizard({ providers, onClose, onComplete }: { providers: Provider[]; onClose: () => void; onComplete: (message: string) => void }) {
  const api = useProviderAPI();
  const [step, setStep] = useState(0);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState("");
  const [provider, setProvider] = useState<ProviderDraft>({
    name: "", base_url: "", auth_header: "Authorization", auth_scheme: "Bearer",
    api_format: "openai", anthropic_version: "2023-06-01", inference_endpoint: "auto", coding_proxy_enabled: false,
    timeout_seconds: 120, max_concurrent_requests: 0, enabled: true, allow_private_network: false, extra_headers: {},
    default_key_balance: "", apply_balance_to_existing_keys: false,
    existing_key_limits: emptyPolicy(), apply_limits_to_existing_keys: false
  });
  const [credentialDrafts, setCredentialDrafts] = useState<CredentialDraft[]>(() => [newCredentialDraft()]);
  const [limits, setLimits] = useState<RatePolicy>(emptyPolicy);
  const [discoveredModels, setDiscoveredModels] = useState<DiscoveredModel[]>([]);
  const [selectedModels, setSelectedModels] = useState<Record<string, string>>({});
  const [modelAccessWarning, setModelAccessWarning] = useState("");
  const [unverifiedCredentialLabels, setUnverifiedCredentialLabels] = useState<string[]>([]);
  const [canContinueWithoutValidation, setCanContinueWithoutValidation] = useState(false);
  const steps = ["Provider", "API keys", "Models", "Review"];

  useEffect(() => {
    // The prefill only fills a still-untouched timeout, so a reply that lands
    // after the sheet closes — or after the operator started typing — is dropped.
    let ignore = false;
    void api<Settings>("/api/admin/settings")
      .then((settings) => {
        if (ignore) return;
        setProvider((current) => (
          current.name || current.base_url ? current : { ...current, timeout_seconds: settings.default_provider_timeout_seconds }
        ));
      })
      .catch(() => undefined);
    return () => { ignore = true; };
  }, []);

  // Four steps of typing sit behind this panel, so a stray backdrop click or an
  // Escape keypress asks before throwing it away.
  const dirty = Boolean(
    provider.name.trim()
    || provider.base_url.trim()
    || credentialDrafts.some((credential) => credential.label.trim() || credential.secret.trim())
    || Object.keys(selectedModels).length > 0
  );

  const inspectKeys = async () => {
    const incomplete = credentialDrafts.some((credential) => Boolean(credential.label.trim()) !== Boolean(credential.secret.trim()));
    const credentials = credentialInputs(credentialDrafts, limits);
    if (incomplete || credentials.length === 0) {
      setError("Add at least one complete API key entry before loading models.");
      return;
    }
    setBusy(true);
    setError("");
    setModelAccessWarning("");
    setCanContinueWithoutValidation(false);
    setUnverifiedCredentialLabels([]);
    try {
      const inspections = await Promise.all(credentials.map((credential) => (
        api<CredentialInspection>("/api/admin/providers/inspect", {
          method: "POST",
          json: { provider: providerPayload(provider), secret: credential.secret }
        })
      )));
      const models = mergeModelCatalogs(inspections.map((inspection) => inspection.models));
      setDiscoveredModels(models);
      setSelectedModels({});
      setModelAccessWarning(inspections.find((inspection) => inspection.valid && inspection.warning)?.warning ?? "");
      const invalid = inspections.findIndex((inspection) => !inspection.valid);
      if (invalid >= 0) {
        setUnverifiedCredentialLabels(credentials.filter((_, index) => !inspections[index].valid).map((credential) => credential.label));
        setCanContinueWithoutValidation(true);
        setError(`${credentials[invalid].label}: ${inspections[invalid].warning || keyCheckFailed}`);
        return;
      }
      setStep(2);
    } catch (caught) {
      setUnverifiedCredentialLabels(credentials.map((credential) => credential.label));
      setCanContinueWithoutValidation(true);
      setError(errorMessage(caught));
    } finally {
      setBusy(false);
    }
  };

  const finish = async () => {
    setBusy(true);
    setError("");
    let createdID = "";
    try {
      const credentials = credentialInputs(credentialDrafts, limits, unverifiedCredentialLabels);
      const created = await api<{ id: string }>("/api/admin/providers", { method: "POST", json: providerPayload(provider) });
      createdID = created.id;
      await api(`/api/admin/providers/${created.id}/credentials`, { method: "POST", json: { credentials } });
      const catalogIDs = new Set(discoveredModels.map((model) => model.id));
      const routes = routeInputsFromSelection(selectedModels, catalogIDs, discoveredModels);
      if (routes.length > 0) {
        await api(`/api/admin/providers/${created.id}/models/bulk`, { method: "POST", json: { models: routes } });
      }
      const unverifiedCount = credentials.filter((credential) => credential.allow_unverified).length;
      const credentialSummary = unverifiedCount
        ? `${credentials.length} API key${credentials.length === 1 ? "" : "s"}, including ${unverifiedCount} saved without validation`
        : `${credentials.length} validated API key${credentials.length === 1 ? "" : "s"}`;
      onComplete(`Provider saved with ${credentialSummary} and ${routes.length} model route${routes.length === 1 ? "" : "s"}.`);
    } catch (caught) {
      if (createdID) {
        // The provider was created and something after it failed, so the half-built
        // provider is removed. If that removal also fails there is a provider on the
        // list with no keys, and saying so is the difference between the operator
        // deleting it and wondering where it came from.
        try {
          await api(`/api/admin/providers/${createdID}`, { method: "DELETE" });
        } catch {
          setError(
            `${errorMessage(caught)} The provider was created before this failed and could not be removed — ${provider.name.trim() || "it"} is in the provider list with no API keys. Delete it there, or open it and finish the setup.`
          );
          return;
        }
      }
      setError(errorMessage(caught));
    } finally {
      setBusy(false);
    }
  };

  return (
    <Sheet
      title="Add provider"
      eyebrow={`Step ${step + 1} of ${steps.length}`}
      onClose={onClose}
      wide
      dirty={dirty}
      discardMessage="Close this panel? The provider, API keys and model choices entered here are not saved yet."
    >
      <div className="stepper">
        {steps.map((label, index) => <span key={label} className={index <= step ? "is-active" : ""}>{label}</span>)}
      </div>
      {error && (
        <InlineNotice tone="danger">
          <div className="wizard-validation-notice">
            <span>{error}</span>
            {step === 1 && canContinueWithoutValidation && (
              <Button type="button" variant="quiet" onClick={() => {
                setError("");
                setStep(2);
              }}>Continue with manual model setup</Button>
            )}
          </div>
        </InlineNotice>
      )}
      {step === 0 && <ProviderFields value={provider} onChange={(next) => {
        setProvider(next);
        setDiscoveredModels([]);
        setSelectedModels({});
        setModelAccessWarning("");
        setUnverifiedCredentialLabels([]);
        setCanContinueWithoutValidation(false);
      }} />}
      {step === 1 && (
        <>
          <CredentialEntries value={credentialDrafts} onChange={(next) => {
            setCredentialDrafts(next);
            setDiscoveredModels([]);
            setSelectedModels({});
            setModelAccessWarning("");
            setUnverifiedCredentialLabels([]);
            setCanContinueWithoutValidation(false);
          }} />
          <fieldset><legend>Shared limits for these API keys</legend><p className="fieldset-note">Usage from every model under this provider consumes the same key limit. Blank means no limit.</p><RateFields value={limits} onChange={setLimits} /></fieldset>
        </>
      )}
      {step === 2 && (
        <>
          {modelAccessWarning && <InlineNotice>{modelAccessWarning}</InlineNotice>}
          <ModelCatalog
            provider={{ slug: providerSlugForUI(provider.name) }}
            models={discoveredModels}
            existing={[]}
            knownRoutes={providers.flatMap((item) => item.models)}
            selected={selectedModels}
            onChange={setSelectedModels}
          />
        </>
      )}
      {step === 3 && (
        <div className="review-list">
          <div><span>Provider</span><strong>{provider.name || "Missing"}</strong><code>{provider.base_url || "Missing base URL"}</code></div>
          <div><span>Model routes</span><strong>{Object.keys(selectedModels).length}</strong><small>{discoveredModels.length} discovered from the provider.</small></div>
          <div><span>API keys</span><strong>{credentialInputs(credentialDrafts, limits).length}</strong><small>{unverifiedCredentialLabels.length ? `${unverifiedCredentialLabels.length} saved without validation, then encrypted.` : "Validated again on save, then encrypted."}</small></div>
        </div>
      )}
      <div className="sheet-actions">
        {step > 0 && <Button variant="quiet" onClick={() => setStep(step - 1)} disabled={busy}>Back</Button>}
        <span />
        {step < steps.length - 1 ? (
          <Button disabled={busy} onClick={() => {
            setError("");
            if (step === 0) {
              if (!provider.name.trim() || !provider.base_url.trim()) {
                setError("Provider name and base URL are required.");
                return;
              }
              // The Foundry preset fills in the shape of the base URL and leaves
              // the resource name to the operator. Carrying the template forward
              // would spend the whole key step failing to reach a host that does
              // not exist.
              if (provider.base_url.includes(FOUNDRY_RESOURCE_PLACEHOLDER)) {
                setError(`Replace ${FOUNDRY_RESOURCE_PLACEHOLDER} in the base URL with your Foundry resource name.`);
                return;
              }
              // The balance field says what is wrong with it in place; the step
              // guard has to agree, or Continue carries an unusable figure into the
              // key step and the wizard fails at the very end instead.
              if (balanceInvalid(provider.default_key_balance)) {
                setError(providerBalanceError(provider.default_key_balance));
                return;
              }
              setStep(1);
              return;
            }
            if (step === 1) {
              void inspectKeys();
              return;
            }
            setStep(step + 1);
          }}>{busy ? "Checking API keys…" : step === 1 ? "Check keys and load models" : "Continue"}</Button>
        ) : (
          /* The action that opens this wizard is called "Add provider" in both
             places it appears, so the button that completes it says the same thing.
             It used to say "Create provider", which reads as a different action from
             the one the operator started. */
          <Button onClick={() => void finish()} disabled={busy}>{busy ? "Adding provider…" : "Add provider"}</Button>
        )}
      </div>
    </Sheet>
  );
}

type ProviderDraft = {
  max_concurrent_requests: number;
  name: string; base_url: string; auth_header: string; auth_scheme: string;
  api_format: "openai" | "anthropic"; anthropic_version: string;
  coding_proxy_enabled: boolean;
  inference_endpoint: "auto" | "chat" | "responses";
  timeout_seconds: number; enabled: boolean; allow_private_network: boolean; extra_headers: Record<string, string>;
  /** Held as text so a blank field stays distinguishable from a zero balance:
   * blank means "do not track", 0 means "nothing left". The API takes a number or
   * null, so this is converted at submit time. */
  default_key_balance: string;
  apply_balance_to_existing_keys: boolean;
  existing_key_limits: RatePolicy;
  apply_limits_to_existing_keys: boolean;
};

/** providerPayload converts a draft into the JSON the admin API expects. The
 * balance field crosses as null when blank, which is what tells the server to
 * stop seeding a figure onto new keys. */
function providerPayload(draft: ProviderDraft) {
  const { default_key_balance, apply_balance_to_existing_keys, ...rest } = draft;
  const trimmed = default_key_balance.trim();
  return {
    ...rest,
    default_key_balance_usd: trimmed === "" ? null : Number(trimmed),
    apply_balance_to_existing_keys: apply_balance_to_existing_keys && trimmed !== "",
    existing_key_limits: draft.existing_key_limits,
    apply_limits_to_existing_keys: draft.apply_limits_to_existing_keys
  };
}

/** providerDraftFrom seeds the edit form from a saved provider. An absent balance
 * becomes a blank field, which is the same thing the operator typed to opt out of
 * tracking it. */
function providerDraftFrom(provider: Provider): ProviderDraft {
  return {
    name: provider.name, base_url: provider.base_url,
    auth_header: provider.auth_header, auth_scheme: provider.auth_scheme,
    api_format: provider.api_format ?? "openai", anthropic_version: provider.anthropic_version ?? "2023-06-01",
    inference_endpoint: provider.inference_endpoint ?? "auto",
    coding_proxy_enabled: provider.coding_proxy_enabled ?? false,
    timeout_seconds: provider.timeout_seconds, max_concurrent_requests: provider.max_concurrent_requests ?? 0, enabled: provider.enabled,
    allow_private_network: provider.allow_private_network, extra_headers: provider.extra_headers,
    default_key_balance: provider.default_key_balance_usd == null ? "" : String(provider.default_key_balance_usd),
    apply_balance_to_existing_keys: false,
    existing_key_limits: provider.credentials[0]?.limits ?? emptyPolicy(),
    apply_limits_to_existing_keys: false
  };
}

/** balanceInvalid reports whether a typed balance is unusable. A blank field is
 * valid and means the balance is not tracked, which is why this cannot simply
 * check Number.isFinite. */
function balanceInvalid(value: string) {
  const trimmed = value.trim();
  if (trimmed === "") return false;
  const parsed = Number(trimmed);
  return !Number.isFinite(parsed) || parsed < 0;
}

/** providerBalanceError states what is wrong with a typed balance, or an empty
 * string when there is nothing to say. */
function providerBalanceError(value: string) {
  return balanceInvalid(value)
    ? "Enter the per-key balance as a positive USD amount, or leave it blank to stop tracking it."
    : "";
}

const GEMINI_OPENAI_BASE_URL = "https://generativelanguage.googleapis.com/v1beta/openai/";

function geminiCompatibilitySuggestion(baseURL: string, apiFormat: ProviderDraft["api_format"]) {
  if (apiFormat !== "openai") return "";
  try {
    const parsed = new URL(baseURL.trim());
    if (parsed.hostname.toLowerCase() === "generativelanguage.googleapis.com" && parsed.pathname.replace(/\/+$/, "") === "/v1beta") {
      return GEMINI_OPENAI_BASE_URL;
    }
  } catch {
    // The regular URL validation remains responsible for incomplete input.
  }
  return "";
}

const FOUNDRY_HOST_SUFFIX = ".services.ai.azure.com";
const FOUNDRY_RESOURCE_PLACEHOLDER = "YOUR-RESOURCE";
const FOUNDRY_CLAUDE_BASE_URL = `https://${FOUNDRY_RESOURCE_PLACEHOLDER}${FOUNDRY_HOST_SUFFIX}/anthropic/v1`;

/** foundryAddressSuggestion reads an Azure Foundry address and reports the base
 * URL and protocol that resource actually serves. The portal shows a "Target
 * URI" naming one endpoint and carrying an ?api-version= query; saved as a base
 * URL it appends a second /messages and every request 404s. Returns null for an
 * address that is not Foundry's, or is already right. */
function foundryAddressSuggestion(baseURL: string, apiFormat: ProviderDraft["api_format"]) {
  const typed = baseURL.trim();
  if (typed.includes(FOUNDRY_RESOURCE_PLACEHOLDER)) return null;
  let parsed: URL;
  try {
    parsed = new URL(typed);
  } catch {
    // The regular URL validation remains responsible for incomplete input.
    return null;
  }
  if (!parsed.hostname.toLowerCase().endsWith(FOUNDRY_HOST_SUFFIX)) return null;
  const path = parsed.pathname.replace(/\/+$/, "").toLowerCase();
  // A bare host says nothing about which family the operator wants, so the
  // protocol already chosen decides; a path that names one overrules it.
  const claude = path === "" ? apiFormat === "anthropic" : path.startsWith("/anthropic");
  if (path !== "" && !claude && !path.startsWith("/openai")) return null;
  const api_format: ProviderDraft["api_format"] = claude ? "anthropic" : "openai";
  const base_url = `${parsed.origin}${claude ? "/anthropic/v1" : "/openai/v1"}`;
  if (base_url.toLowerCase() === typed.toLowerCase() && api_format === apiFormat) return null;
  return { base_url, api_format, protocolChanged: api_format !== apiFormat };
}

/** applyFoundryAddress accepts the suggestion. The authentication fields move
 * only when the protocol does, so a header the operator typed for a working
 * provider survives a base URL correction. */
function applyFoundryAddress(value: ProviderDraft, suggestion: { base_url: string; api_format: ProviderDraft["api_format"] }): ProviderDraft {
  if (suggestion.api_format === value.api_format) return { ...value, base_url: suggestion.base_url };
  return {
    ...value,
    base_url: suggestion.base_url,
    api_format: suggestion.api_format,
    auth_header: suggestion.api_format === "anthropic" ? "X-Api-Key" : "Authorization",
    auth_scheme: suggestion.api_format === "anthropic" ? "" : "Bearer",
    anthropic_version: value.anthropic_version || "2023-06-01"
  };
}

/** foundryHasNoResourceAPIs reports a provider that publishes only Messages.
 * Foundry serves no Files or Batches endpoint, so naming one as the default
 * Anthropic resource provider fails every upload. The backend refuses the save;
 * this greys the option out before the operator gets that far. */
function foundryHasNoResourceAPIs(provider: Provider) {
  try {
    return new URL(provider.base_url).hostname.toLowerCase().endsWith(FOUNDRY_HOST_SUFFIX);
  } catch {
    return false;
  }
}

function ProviderFields({ value, onChange, existingKeys }: { value: ProviderDraft; onChange: (value: ProviderDraft) => void; existingKeys?: number }) {
  const geminiSuggestion = geminiCompatibilitySuggestion(value.base_url, value.api_format);
  const foundrySuggestion = foundryAddressSuggestion(value.base_url, value.api_format);
  const balanceError = providerBalanceError(value.default_key_balance);
  const balanceErrorID = useId();
  const useOfficialPreset = (kind: "openai" | "anthropic") => onChange({
    ...value,
    name: value.name.trim() || (kind === "openai" ? "OpenAI" : "Anthropic"),
    base_url: kind === "openai" ? "https://api.openai.com/v1" : "https://api.anthropic.com/v1",
    api_format: kind,
    auth_header: kind === "openai" ? "Authorization" : "X-Api-Key",
    auth_scheme: kind === "openai" ? "Bearer" : "",
    anthropic_version: value.anthropic_version || "2023-06-01"
  });
  // Foundry serves Claude through Anthropic's own Messages API, on a base URL
  // built from the resource name. A resource already typed is kept and cleaned;
  // otherwise the field carries the shape, with the name left to fill in.
  const useFoundryPreset = () => {
    let base_url = FOUNDRY_CLAUDE_BASE_URL;
    try {
      const parsed = new URL(value.base_url.trim());
      if (parsed.hostname.toLowerCase().endsWith(FOUNDRY_HOST_SUFFIX)) base_url = `${parsed.origin}/anthropic/v1`;
    } catch {
      // An address that is not a URL yet simply gets the template.
    }
    onChange({
      ...value,
      name: value.name.trim() || "Foundry Claude",
      base_url,
      api_format: "anthropic",
      auth_header: "X-Api-Key",
      auth_scheme: "",
      anthropic_version: value.anthropic_version || "2023-06-01"
    });
  };
  return (
    <div className="form-stack">
      <div className="button-row">
        <span className="muted">Official provider setup</span>
        <Button type="button" variant="quiet" onClick={() => useOfficialPreset("openai")}>Use OpenAI</Button>
        <Button type="button" variant="quiet" onClick={() => useOfficialPreset("anthropic")}>Use Anthropic</Button>
        <Button type="button" variant="quiet" onClick={useFoundryPreset}>Use Foundry Claude</Button>
      </div>
      <label className="field"><span>API protocol <small>Controls authentication, validation and upstream request format</small></span><select value={value.api_format} onChange={(event) => {
        const api_format = event.target.value as "openai" | "anthropic";
        onChange({
          ...value,
          api_format,
          auth_header: api_format === "anthropic" ? "X-Api-Key" : "Authorization",
          auth_scheme: api_format === "anthropic" ? "" : "Bearer",
          anthropic_version: value.anthropic_version || "2023-06-01"
        });
      }}><option value="openai">OpenAI-compatible</option><option value="anthropic">Anthropic-compatible</option></select></label>
      {value.api_format === "openai" && <Toggle checked={value.coding_proxy_enabled} onChange={(coding_proxy_enabled) => onChange({ ...value, coding_proxy_enabled })}
        label="Use coding proxy"
        description="Send text requests through the server's coding compatibility proxy. Uses Responses API and keeps the key selected by Rotakey. Turn off to connect directly."
      />}
      {value.api_format === "openai" && !value.coding_proxy_enabled && <label className="field"><span>Upstream text API <small>Applies to every text model on this provider, including model checks</small></span>
        <select value={value.inference_endpoint} onChange={(event) => onChange({ ...value, inference_endpoint: event.target.value as ProviderDraft["inference_endpoint"] })}>
          <option value="auto">Use model settings (automatic compatibility)</option>
          <option value="chat">Chat Completions only - /v1/chat/completions</option>
          <option value="responses">Responses API only - /v1/responses</option>
        </select>
      </label>}
      {value.api_format === "openai" && !value.coding_proxy_enabled && value.inference_endpoint !== "auto" && <InlineNotice>
        {value.inference_endpoint === "responses" ? "All text requests and model checks use the provider's Responses API." : "All text requests and model checks use the provider's Chat Completions API."}
        {" "}Client requests are translated automatically. Per-model endpoint flags are overridden. Audio and embeddings keep their own endpoints.
      </InlineNotice>}
      <label className="field"><span>Name <small>An internal identifier is generated automatically</small></span><input required placeholder="Groq production" value={value.name} onChange={(e) => onChange({ ...value, name: e.target.value })} /></label>
      <label className="field"><span>{value.api_format === "anthropic" ? "Anthropic-compatible" : "OpenAI-compatible"} base URL <small>Include the provider's compatibility prefix</small></span><input type="url" required placeholder={value.api_format === "anthropic" ? "https://api.anthropic.com/v1" : "https://api.provider.com/v1"} value={value.base_url} onChange={(e) => onChange({ ...value, base_url: e.target.value })} /></label>
      <button type="button" className="button button--quiet" onClick={() => onChange({ ...value, name: "OpenCode", base_url: "https://opencode.ai/zen/v1", api_format: "openai", auth_header: "Authorization", auth_scheme: "Bearer" })}>Use OpenCode free proxy</button>
      {value.base_url.startsWith("https://opencode.ai") && <InlineNotice>OpenCode discovery and calls use the private proxy. Add <code>public</code> as the free-tier API key. Both OpenAI and Anthropic clients can use the published models.</InlineNotice>}
      {geminiSuggestion && <InlineNotice>
        Gemini native API URL detected. OpenAI compatibility requires <code>{geminiSuggestion}</code>{" "}
        <button type="button" className="button button--quiet" onClick={() => onChange({ ...value, base_url: geminiSuggestion })}>Use compatible URL</button>
      </InlineNotice>}
      {foundrySuggestion && <InlineNotice>
        Azure Foundry address detected. This resource serves its deployments from <code>{foundrySuggestion.base_url}</code>
        {foundrySuggestion.protocolChanged && `, through the ${foundrySuggestion.api_format === "anthropic" ? "Anthropic" : "OpenAI"}-compatible protocol`}.{" "}
        <button type="button" className="button button--quiet" onClick={() => onChange(applyFoundryAddress(value, foundrySuggestion))}>
          {foundrySuggestion.protocolChanged ? "Use Foundry base URL and protocol" : "Use Foundry base URL"}
        </button>
      </InlineNotice>}
      {value.base_url.includes(FOUNDRY_RESOURCE_PLACEHOLDER) && <InlineNotice tone="warning">
        Replace <code>{FOUNDRY_RESOURCE_PLACEHOLDER}</code> with your Foundry resource name — the first label of the Target URI the Azure portal shows beside the deployment.
      </InlineNotice>}
      <div className="field-pair">
        <label className="field"><span>Authentication header</span><input value={value.auth_header} onChange={(e) => onChange({ ...value, auth_header: e.target.value })} /></label>
        <label className="field">
          <span>Authentication scheme</span>
          <input
            placeholder={value.api_format === "anthropic" ? "Leave blank" : "Bearer"}
            value={value.auth_scheme}
            disabled={value.api_format === "anthropic"}
            onChange={(e) => onChange({ ...value, auth_scheme: e.target.value })}
          />
        </label>
      </div>
      {value.api_format === "anthropic" && <label className="field"><span>Anthropic API version <small>Sent upstream with every request</small></span><input value={value.anthropic_version} onChange={(e) => onChange({ ...value, anthropic_version: e.target.value })} /></label>}
      <label className="field"><span>Timeout seconds</span><input type="number" min={1} max={900} value={value.timeout_seconds} onChange={(e) => onChange({ ...value, timeout_seconds: Number(e.target.value) })} /></label>
      <label className="field"><span>Maximum running requests</span><input type="number" min={0} step={1} value={value.max_concurrent_requests} onChange={(e) => onChange({ ...value, max_concurrent_requests: Number(e.target.value) })} /><small>0 = Unlimited. Shared across every model and key on this provider. Extra requests wait for a slot and key quota.</small></label>
      <fieldset>
        <legend>Balance per API key</legend>
        <p className="fieldset-note">
          Type the credit sitting on one key of this account and every key added here starts with that
          figure. Rotakey subtracts the estimated cost of each request it serves and shows what is left.
          Leave it blank to not track balances on this provider.
        </p>
        <label className="field">
          <span>Balance per key <small>USD</small></span>
          <input
            type="number" min={0} step="0.01" inputMode="decimal" placeholder="Not tracked"
            value={value.default_key_balance}
            aria-invalid={balanceError ? true : undefined}
            /* aria-invalid alone says a field is wrong without saying why, so the
               notice below is bound to the input as its description. */
            aria-describedby={balanceError ? balanceErrorID : undefined}
            onChange={(event) => onChange({ ...value, default_key_balance: event.target.value })}
          />
        </label>
        {balanceError && <div id={balanceErrorID}><InlineNotice tone="danger">{balanceError}</InlineNotice></div>}
        {existingKeys !== undefined && existingKeys > 0 && (
          /* Applying the figure to every key needs a figure. The toggle used to be
             live-looking but inert while the field above was blank — clicking it did
             nothing and said nothing. Now it is disabled, and its own description
             says what to do to make it available. */
          <Toggle
            checked={value.apply_balance_to_existing_keys && value.default_key_balance.trim() !== ""}
            disabled={value.default_key_balance.trim() === ""}
            onChange={(apply_balance_to_existing_keys) => onChange({ ...value, apply_balance_to_existing_keys })}
            label={`Apply to all ${existingKeys} existing key${existingKeys === 1 ? "" : "s"}`}
            description={value.default_key_balance.trim() === ""
              ? "Enter a balance per key above to use this."
              : "Records a top-up across the whole account: every key's balance becomes this figure and its recorded spend is cleared."}
          />
        )}
      </fieldset>
      {existingKeys !== undefined && existingKeys > 0 && <fieldset>
        <legend>Same rate limits for every API key</legend>
        <p className="fieldset-note">Set one shared policy, then apply it to all keys already saved under this provider. Individual key limits can still be edited afterward.</p>
        <RateFields value={value.existing_key_limits} onChange={(existing_key_limits) => onChange({ ...value, existing_key_limits })} />
        <Toggle
          checked={value.apply_limits_to_existing_keys}
          onChange={(apply_limits_to_existing_keys) => onChange({ ...value, apply_limits_to_existing_keys })}
          label={`Apply these limits to all ${existingKeys} key${existingKeys === 1 ? "" : "s"}`}
          description="Saving the provider will replace each existing key's shared provider-wide rate limits with these values. Blank fields remove that limit."
        />
      </fieldset>}
      <Toggle checked={value.enabled} onChange={(enabled) => onChange({ ...value, enabled })} label="Provider is on" description="A provider that is off is never considered for routing." />
      <Toggle checked={value.allow_private_network} onChange={(allow_private_network) => onChange({ ...value, allow_private_network })} label="Allow private-network target" description="Also permits HTTP. Enable only for a provider you operate on this VPS or LAN." />
    </div>
  );
}

function ProviderForm({ provider, providers, onClose, onComplete, notify }: { provider: Provider; providers: Provider[]; onClose: () => void; onComplete: (message: string) => void; notify: (message: string, tone?: "success" | "danger") => void }) {
  const api = useProviderAPI();
  // The panel reads its provider out of the list that reloads every ten seconds,
  // so recomputing the baseline on every render made an unrelated upstream change
  // — a health check, a request counter — read as unsaved local edits: the discard
  // prompt fired on a form nobody had typed in, and saving pushed the older
  // snapshot back over the newer values. The baseline is the provider as it stood
  // when the panel opened, and it only moves when the panel switches resource.
  const baseline = useRef<{ id: string; draft: ProviderDraft } | null>(null);
  if (baseline.current?.id !== provider.id) {
    baseline.current = { id: provider.id, draft: providerDraftFrom(provider) };
  }
  const saved = baseline.current.draft;
  const [draft, setDraft] = useState<ProviderDraft>(saved);
  const initialAlternative = useRef(provider.alternative_provider_id || "");
  const [alternative, setAlternative] = useState(initialAlternative.current);
  const [busy, setBusy] = useState(false);
  const dirty = JSON.stringify(draft) !== JSON.stringify(saved) || alternative !== initialAlternative.current;
  const isAlternative = providers.some((item) => item.alternative_provider_id === provider.id);
  const selectedAlternative = providers.find((item) => item.id === alternative);
  const matchingAliases = selectedAlternative ? provider.models.filter((model) => model.enabled && selectedAlternative.models.some((other) => other.enabled && other.public_alias === model.public_alias)).length : 0;
  return (
    <Sheet
      title={`Edit ${provider.name}`}
      eyebrow="Provider settings"
      onClose={onClose}
      dirty={dirty}
      discardMessage="Close this panel? The provider changes here are not saved yet."
    >
      <form
        onSubmit={(event) => {
          event.preventDefault();
          // The balance field renders its own bound error, but nothing stopped the
          // submit: a typed "-5" was sent, and the server's rejection came back as
          // a toast that said less than the message already on screen.
          if (balanceInvalid(draft.default_key_balance)) {
            notify(providerBalanceError(draft.default_key_balance), "danger");
            return;
          }
          setBusy(true);
          void api(`/api/admin/providers/${provider.id}`, { method: "PUT", json: providerPayload(draft) })
            .then(() => api(`/api/admin/providers/${provider.id}/fallback`, { method: "PUT", json: { alternative_provider_id: alternative } }))
            .then(() => onComplete(`${draft.name} updated.`))
            .catch((caught) => notify(errorMessage(caught), "danger"))
            .finally(() => setBusy(false));
        }}
      >
        <ProviderFields value={draft} onChange={setDraft} existingKeys={provider.credentials.length} />
        <fieldset>
          <legend>Alternative provider</legend>
          <p>Used only when this provider fails, is unavailable, or reaches its rate limit. Models are matched by the exact public alias. Normal traffic stays on primary providers.</p>
          {isAlternative ? <p>This provider is reserved as an alternative. It receives no normal traffic and cannot have its own alternative.</p> : <>
            <label htmlFor="alternative-provider">Use as backup</label>
            <select id="alternative-provider" value={alternative} onChange={(event) => setAlternative(event.target.value)} disabled={busy}>
              <option value="">No alternative provider</option>
              {providers.filter((item) => item.id !== provider.id && !item.alternative_provider_id).map((item) => <option key={item.id} value={item.id}>{item.name}{item.enabled ? "" : " (disabled)"}</option>)}
            </select>
            {selectedAlternative && <p>{matchingAliases} matching enabled model aliases. {selectedAlternative.enabled ? "Unused backup aliases receive no normal requests. Primary traffic resumes automatically when its cooldown expires." : "This alternative is disabled. Enable it before it can serve requests."}</p>}
          </>}
        </fieldset>
        <div className="sheet-actions"><span /><Button type="submit" disabled={busy}>{busy ? "Saving…" : "Save provider"}</Button></div>
      </form>
    </Sheet>
  );
}

type CredentialInspection = {
  valid: boolean;
  catalog_available: boolean;
  protocol_verified: boolean;
  protocol: "openai" | "anthropic";
  detected_protocol?: "openai" | "anthropic";
  status_code: number;
  latency_ms: number;
  models: DiscoveredModel[];
  warning?: string;
  credential_id?: string;
  credential_label?: string;
  credential_tries?: number;
  auto_recovered?: boolean;
  recovery_steps?: string[];
};

type BatchCredentialFailure = {
  label: string;
  secret: string;
  error: string;
  statusCode: number;
};

function CredentialBatchForm({ provider, onClose, onComplete, onRefresh, notify }: {
  provider: Provider;
  onClose: () => void;
  onComplete: (message: string) => void;
  onRefresh: () => void;
  notify: (message: string, tone?: "success" | "danger") => void;
}) {
  const api = useProviderAPI();
  const [keyText, setKeyText] = useState("");
  const [checkProtocol, setCheckProtocol] = useState(true);
  const [firstIsPrimary, setFirstIsPrimary] = useState(false);
  const [limits, setLimits] = useState<RatePolicy>(emptyPolicy);
  const [balance, setBalance] = useState(
    provider.default_key_balance_usd === null || provider.default_key_balance_usd === undefined
      ? ""
      : String(provider.default_key_balance_usd)
  );
  const [failures, setFailures] = useState<BatchCredentialFailure[]>([]);
  const [savedCount, setSavedCount] = useState(0);
  const [duplicateCount, setDuplicateCount] = useState(0);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState("");

  const pastedSecrets = uniqueKeyLines(keyText);
  const dirty = Boolean(keyText.trim())
    || !checkProtocol
    || firstIsPrimary
    || JSON.stringify(limits) !== JSON.stringify(emptyPolicy())
    || balance !== (provider.default_key_balance_usd === null || provider.default_key_balance_usd === undefined
      ? ""
      : String(provider.default_key_balance_usd));

  const clearResults = () => {
    setFailures([]);
    setSavedCount(0);
    setDuplicateCount(0);
    setError("");
  };

  const save = async () => {
    if (pastedSecrets.length === 0) {
      setError("Paste at least one API key, with one key on each line.");
      return;
    }
    if (pastedSecrets.length > 100) {
      setError("Add no more than 100 API keys at once.");
      return;
    }
    if (balanceInvalid(balance)) {
      setError("Enter a valid non-negative USD balance for each key, or leave it blank.");
      return;
    }
    const tooShort = pastedSecrets.filter((secret) => secret.length < 8);
    const candidates = pastedSecrets.filter((secret) => secret.length >= 8);
    if (candidates.length === 0) {
      setFailures(tooShort.map((secret, index) => ({
        label: `Key ${index + 1}`, secret, error: "This API key is shorter than 8 characters.", statusCode: 0
      })));
      setError("None of the pasted lines contains a complete API key.");
      return;
    }

    const entries = automaticCredentialEntries(
      provider,
      candidates,
      new Map(failures.map((failure) => [failure.secret, failure.label]))
    );
    const trimmedBalance = balance.trim();
    const parsedBalance = trimmedBalance === "" ? null : Number(trimmedBalance);
    setBusy(true);
    setError("");
    setFailures([]);
    setSavedCount(0);
    setDuplicateCount(Math.max(0, keyText.split(/\r?\n/).map((line) => line.trim()).filter(Boolean).length - pastedSecrets.length));
    try {
      const credentials = entries.map((entry, index) => ({
        label: entry.label,
        secret: entry.secret,
        is_primary: firstIsPrimary && index === 0,
        enabled: true,
        limits,
        balance_usd: parsedBalance,
        skip_protocol_check: !checkProtocol
      }));
      const result = await api<{
        saved: { id: string; label: string; models: number; protocol_verified: boolean }[];
        failed: { label: string; error: string; status_code: number }[];
      }>(`/api/admin/providers/${provider.id}/credentials`, {
        method: "POST",
        json: { credentials, save_valid_only: true }
      });
      const byLabel = new Map(entries.map((entry) => [entry.label, entry.secret]));
      const rejected = result.failed.map((failure) => ({
        label: failure.label,
        secret: byLabel.get(failure.label) ?? "",
        error: failure.error || keyCheckFailed,
        statusCode: failure.status_code || 0
      }));
      rejected.push(...tooShort.map((secret, index) => ({
        label: `Invalid line ${index + 1}`, secret, error: "This API key is shorter than 8 characters.", statusCode: 0
      })));

      setSavedCount(result.saved.length);
      setFailures(rejected);
      setKeyText(rejected.map((failure) => failure.secret).filter(Boolean).join("\n"));
      if (result.saved.length > 0) onRefresh();
      if (rejected.length === 0) {
        onComplete(`${result.saved.length} API key${result.saved.length === 1 ? "" : "s"} verified, saved, and added to ${provider.models.length} existing model route${provider.models.length === 1 ? "" : "s"}.`);
      } else if (result.saved.length > 0) {
        notify(`${result.saved.length} valid API key${result.saved.length === 1 ? " was" : "s were"} saved. ${rejected.length} failed and remain here for retry or removal.`, "danger");
      } else {
        setError(`All ${rejected.length} API keys failed verification. Review or remove them below.`);
      }
    } catch (caught) {
      setError(errorMessage(caught));
    } finally {
      setBusy(false);
    }
  };

  return (
    <Sheet
      title="Add API keys"
      eyebrow={provider.name}
      onClose={onClose}
      wide
      dirty={dirty}
      discardMessage="Close this panel? The API keys and limits typed here are not saved yet."
    >
      <form onSubmit={(event) => { event.preventDefault(); void save(); }}>
        {error && <InlineNotice tone="danger">{error}</InlineNotice>}
        {savedCount > 0 && <InlineNotice tone="success">{savedCount} valid API key{savedCount === 1 ? " was" : "s were"} saved and joined this provider's existing model routes.</InlineNotice>}
        {duplicateCount > 0 && <InlineNotice>{duplicateCount} duplicate pasted line{duplicateCount === 1 ? " was" : "s were"} ignored.</InlineNotice>}
        <label className="field">
          <span>API keys <small>One key per line</small></span>
          <textarea
            required
            rows={10}
            spellCheck={false}
            autoComplete="off"
            placeholder={`sk-key-one\nsk-key-two\nsk-key-three`}
            value={keyText}
            onChange={(event) => { setKeyText(event.target.value); clearResults(); }}
          />
          <small>Paste the whole list once. Labels are generated automatically; blank and duplicate lines are ignored.</small>
        </label>
        <Toggle
          checked={firstIsPrimary}
          onChange={setFirstIsPrimary}
          label="Use first valid key as primary"
          description="Optional. If the first line fails verification, the provider's current primary key is left unchanged."
        />
        <Toggle
          checked={checkProtocol}
          onChange={(value) => { setCheckProtocol(value); clearResults(); }}
          label="Check inference protocol"
          description="Turn this off when the model catalog works but the provider blocks protocol probes. Every line is still verified through the model catalog."
        />
        <div className="validation-action">
          <div>
            <strong>Verify and save all valid keys</strong>
            <small>One failed key does not block the others. Saved keys immediately join all {provider.models.length} existing model routes.</small>
          </div>
          <code>{pastedSecrets.length} key{pastedSecrets.length === 1 ? "" : "s"}</code>
        </div>
        {failures.length > 0 && (
          <div className="credential-entry-list" aria-label="API keys that failed verification">
            <div className="credential-entry-list__intro"><div><strong>Failed API keys</strong><small>These were not saved. Remove them or leave them here and retry.</small></div></div>
            {failures.map((failure) => (
              <section className="credential-entry" key={`${failure.label}-${failure.secret}`}>
                <header>
                  <span><strong>{failure.label}</strong><small>{maskedSecret(failure.secret)}{failure.statusCode ? ` · HTTP ${failure.statusCode}` : ""}</small></span>
                  <Button
                    type="button"
                    variant="quiet"
                    onClick={() => {
                      const remaining = failures.filter((item) => item !== failure);
                      setFailures(remaining);
                      setKeyText(remaining.map((item) => item.secret).filter(Boolean).join("\n"));
                      if (remaining.length === 0) setError("");
                    }}
                  ><Trash2 size={13} aria-hidden="true" /> Remove</Button>
                </header>
                <InlineNotice tone="danger">{failure.error}</InlineNotice>
              </section>
            ))}
          </div>
        )}
        <fieldset><legend>Shared limits for these API keys</legend><p className="fieldset-note">The same limits are applied separately to every new key. Blank means no limit.</p><RateFields value={limits} onChange={setLimits} /></fieldset>
        <fieldset>
          <legend>Balance for each new API key</legend>
          <p className="fieldset-note">Optional. This amount is assigned to every key in this batch. Leave it blank to keep their balances untracked.</p>
          <label className="field">
            <span>Balance <small>USD per API key</small></span>
            <input type="number" min="0" step="0.000001" placeholder="Not tracked" value={balance} onChange={(event) => setBalance(event.target.value)} />
          </label>
        </fieldset>
        <div className="sheet-actions">
          <span />
          <Button type="submit" disabled={busy}>{busy ? "Verifying and saving…" : `Verify and add ${pastedSecrets.length || "all"} key${pastedSecrets.length === 1 ? "" : "s"}`}</Button>
        </div>
      </form>
    </Sheet>
  );
}

function CredentialForm({ provider, knownRoutes, credential, onClose, onComplete, onRefresh, notify }: { provider: Provider; knownRoutes: ModelRoute[]; credential?: Credential; onClose: () => void; onComplete: (message: string) => void; onRefresh: () => void; notify: (message: string, tone?: "success" | "danger") => void }) {
  const api = useProviderAPI();
  const ask = useConfirm();
  const [label, setLabel] = useState(credential?.label ?? "");
  const [secret, setSecret] = useState("");
  const [isPrimary, setIsPrimary] = useState(credential?.is_primary ?? false);
  const [enabled, setEnabled] = useState(credential?.enabled ?? true);
  const [checkProtocol, setCheckProtocol] = useState(true);
  const [limits, setLimits] = useState<RatePolicy>(credential?.limits ?? emptyPolicy());
  // The balance is held as the raw text so an empty field stays distinguishable
  // from a zero balance: empty means "do not track", 0 means "nothing left".
  const [balance, setBalance] = useState(
    credential?.balance_usd === null || credential?.balance_usd === undefined ? "" : String(credential.balance_usd)
  );
  const [resetSpend, setResetSpend] = useState(false);
  const [inspection, setInspection] = useState<CredentialInspection | null>(null);
  const [checkedSecret, setCheckedSecret] = useState("");
  const [selectedModels, setSelectedModels] = useState<Record<string, string>>({});
  const [selectedModel, setSelectedModel] = useState(provider.models[0]?.id ?? "");
  const [modelLimits, setModelLimits] = useState<RatePolicy>(() => credential?.model_limits[provider.models[0]?.id] ?? emptyPolicy());
  const [busy, setBusy] = useState(false);
  // Deleting has its own flag rather than sharing `busy` with save: the button used
  // to grey out with its label unchanged, so on a slow link the operator could not
  // tell whether the request had gone out.
  const [deleting, setDeleting] = useState(false);
  const [labelTouched, setLabelTouched] = useState(false);
  const [secretTouched, setSecretTouched] = useState(false);
  // Saving the model limit is its own request, separate from the panel's Save.
  // Both buttons used to call onComplete, which closes the panel — so saving a
  // model limit threw away every other edit in the form without saying so.
  const [limitBusy, setLimitBusy] = useState<"save" | "clear" | null>(null);
  const fieldID = useId();

  useEffect(() => {
    setModelLimits(credential?.model_limits[selectedModel] ?? emptyPolicy());
  }, [selectedModel, credential?.id]);

  const labelInvalid = labelTouched && !label.trim();
  const secretInvalid = secretTouched && !credential && secret.trim().length < 8;
  // Anything typed here is lost on a stray backdrop click, so the sheet asks
  // first. A saved key being re-checked is not itself a change.
  const dirty = Boolean(
    secret.trim()
    || label !== (credential?.label ?? "")
    || isPrimary !== (credential?.is_primary ?? false)
    || enabled !== (credential?.enabled ?? true)
    || !checkProtocol
    || resetSpend
    || Object.keys(selectedModels).length > 0
  );

  const checkKey = async (): Promise<CredentialInspection | null> => {
    setBusy(true);
    setInspection(null);
    setSelectedModels({});
    try {
      let result: CredentialInspection;
      if (credential && !secret.trim()) {
        result = await api<CredentialInspection>(`/api/admin/providers/${provider.id}/models/discover`, {
          method: "POST",
          json: { credential_id: credential.id, skip_protocol_check: !checkProtocol }
        });
      } else {
        if (secret.trim().length < 8) {
          notify("Enter a complete API key before checking it.", "danger");
          return null;
        }
        result = await api<CredentialInspection>(`/api/admin/providers/${provider.id}/credentials/inspect`, {
          method: "POST",
          json: { secret, skip_protocol_check: !checkProtocol }
        });
      }
      setInspection(result);
      setCheckedSecret(secret.trim());
      if (!result.valid) {
        notify(result.warning || "The provider rejected this API key.", "danger");
      }
      return result;
    } catch (caught) {
      notify(errorMessage(caught), "danger");
      return null;
    } finally {
      setBusy(false);
    }
  };

  const save = async () => {
    let checked = inspection;
    const canContinueWithSavedKey = Boolean(credential && checked && !checked.valid && !secret.trim());
    if ((!checked?.valid && !canContinueWithSavedKey) || (secret.trim() && checkedSecret !== secret.trim())) {
      checked = await checkKey();
      if (!checked?.valid) return;
    }
    const trimmedBalance = balance.trim();
    const parsedBalance = trimmedBalance === "" ? null : Number(trimmedBalance);
    if (parsedBalance !== null && (!Number.isFinite(parsedBalance) || parsedBalance < 0)) {
      notify("Enter the API key balance as a positive USD amount, or leave it blank to stop tracking it.", "danger");
      return;
    }
    setBusy(true);
    try {
      let discovered: DiscoveredModel[] = checked?.models ?? [];
      if (credential) {
        const result = await api<{ models: DiscoveredModel[] }>(`/api/admin/credentials/${credential.id}`, {
          method: "PUT",
          json: { label, secret, is_primary: isPrimary, enabled, limits, balance_usd: parsedBalance, reset_spend: resetSpend, skip_protocol_check: !checkProtocol }
        });
        discovered = result.models ?? discovered;
      } else {
        const credentials = [{ label, secret, is_primary: isPrimary, enabled, limits, balance_usd: parsedBalance, skip_protocol_check: !checkProtocol }];
        const result = await api<{ models: DiscoveredModel[] }>(`/api/admin/providers/${provider.id}/credentials`, {
          method: "POST",
          json: { credentials }
        });
        discovered = result.models ?? discovered;
      }
      const discoveredIDs = new Set(discovered.map((model) => model.id));
      const routes = routeInputsFromSelection(selectedModels, discoveredIDs, discovered);
      if (routes.length > 0) {
        await api(`/api/admin/providers/${provider.id}/models/bulk`, {
          method: "POST",
          json: { models: routes }
        });
      }
      onComplete(`${credential ? "API key updated" : "API key added"} and ${routes.length} model route${routes.length === 1 ? "" : "s"} enabled.`);
    } catch (caught) {
      notify(errorMessage(caught), "danger");
    } finally {
      setBusy(false);
    }
  };

  return (
    <Sheet
      title={credential ? `Edit ${credential.label}` : "Add API key"}
      eyebrow={provider.name}
      onClose={onClose}
      wide
      dirty={dirty}
      discardMessage="Close this panel? The API key and limits typed here are not saved yet."
      actions={credential ? <Button variant="danger" disabled={busy || deleting} onClick={() => {
        void (async () => {
          const confirmed = await ask({
            title: `Delete API key ${credential.label}?`,
            body: "Requests routed to it move to the provider's other keys. This cannot be undone.",
            confirmLabel: "Delete API key"
          });
          if (!confirmed) return;
          setDeleting(true);
          try {
            await api(`/api/admin/credentials/${credential.id}`, { method: "DELETE" });
            onComplete(`API key ${credential.label} deleted.`);
          } catch (caught) {
            notify(errorMessage(caught), "danger");
          } finally {
            setDeleting(false);
          }
        })();
      }}><Trash2 size={14} aria-hidden="true" /> {deleting ? "Deleting…" : "Delete key"}</Button> : undefined}
    >
      {/* A key that cannot serve is a failure; a note on a key that still routes is
          only something to check. The two are told apart here the same way the
          provider banner and the dashboard alerts tell them apart. */}
      {credential?.validation_error && (isUnusableKey(credential)
        ? <InlineNotice tone="danger">{credential.validation_error}</InlineNotice>
        : <InlineNotice tone="warning">{credential.validation_error} This key still receives traffic.</InlineNotice>)}
      {/* The sheet body is a form, so the browser's own `required` and `type`
          validation runs and Enter submits from any field. */}
      <form
        onSubmit={(event) => {
          event.preventDefault();
          setLabelTouched(true);
          setSecretTouched(true);
          void save();
        }}
      >
      <div className="field-pair">
        <label className="field">
          <span>Label</span>
          <input
            required
            placeholder="Production key"
            value={label}
            aria-invalid={labelInvalid || undefined}
            aria-describedby={labelInvalid ? `${fieldID}-label-error` : undefined}
            onBlur={() => setLabelTouched(true)}
            onChange={(e) => setLabel(e.target.value)}
          />
          {labelInvalid && <small className="field-error" id={`${fieldID}-label-error`}>Give the key a name you will recognise in the logs.</small>}
        </label>
        <label className="field">
          <span>{credential ? "Replacement API key" : "API key"} <small>{credential ? "Leave blank to check the saved key" : ""}</small></span>
          <input
            type="password"
            required={!credential}
            autoComplete="new-password"
            spellCheck={false}
            value={secret}
            aria-invalid={secretInvalid || undefined}
            aria-describedby={secretInvalid ? `${fieldID}-secret-error` : undefined}
            onBlur={() => setSecretTouched(true)}
            onChange={(e) => {
              setSecret(e.target.value);
              setInspection(null);
              setSelectedModels({});
            }}
          />
          {secretInvalid && <small className="field-error" id={`${fieldID}-secret-error`}>Paste the whole key — this one looks truncated.</small>}
        </label>
      </div>
      <Toggle checked={isPrimary} onChange={setIsPrimary} label="Use as primary" description="Optional. This key is tried first while it has capacity; other keys remain fallbacks." />
      <Toggle checked={enabled} onChange={setEnabled} label="Enable API key" description="Re-enabling also clears quarantine and circuit-breaker state." />
      <Toggle
        checked={checkProtocol}
        onChange={(checked) => {
          setCheckProtocol(checked);
          setInspection(null);
          setSelectedModels({});
        }}
        label="Check inference protocol"
        description="Turn this off when the model catalog works but the provider blocks protocol probes. The key can still be saved and used."
      />
      <div className="validation-action">
        <div>
          <strong>{checkProtocol ? "Check the key and load models" : "Verify key and load models"}</strong>
          <small>{checkProtocol ? "Rotakey loads `/models` and verifies the configured inference protocol." : "Rotakey verifies the key through `/models` without sending an inference probe."}</small>
        </div>
        <Button type="button" variant="quiet" disabled={busy} onClick={() => void checkKey()}>
          <RefreshCw size={14} aria-hidden="true" /> {busy ? "Checking…" : checkProtocol ? "Check key" : "Load models"}
        </Button>
      </div>
      {inspection && (
        <InlineNotice tone={inspection.valid ? "success" : "danger"}>
          {inspection.valid
            ? inspection.protocol_verified
              ? `API key and ${inspection.protocol} base URL verified · ${inspection.models.length} models loaded · ${inspection.latency_ms} ms`
              : `API key and model catalog verified · protocol check skipped · ${inspection.models.length} models loaded · ${inspection.latency_ms} ms`
            : inspection.warning || keyCheckFailed}
        </InlineNotice>
      )}
      {inspection && (
        <ModelCatalog
          provider={provider}
          models={inspection.models}
          existing={provider.models}
          knownRoutes={knownRoutes}
          selected={selectedModels}
          onChange={setSelectedModels}
        />
      )}
      <fieldset><legend>Shared API key limits</legend><p className="fieldset-note">Requests from every model under this provider consume these limits together. Blank means no limit.</p><RateFields value={limits} onChange={setLimits} /></fieldset>
      <CredentialBalanceFields
        credential={credential}
        balance={balance}
        onBalanceChange={setBalance}
        resetSpend={resetSpend}
        onResetSpendChange={setResetSpend}
      />
      {credential && provider.models.length > 0 && (
        <fieldset>
          <legend>Optional model-specific limit</legend>
          <p className="fieldset-note">Leave this unset to use only the shared key limit. When set, both shared and model limits must have capacity.</p>
          <label className="field"><span>Model route</span><select value={selectedModel} onChange={(e) => setSelectedModel(e.target.value)}>{provider.models.map((model) => <option key={model.id} value={model.id}>{model.public_alias}</option>)}</select></label>
          <RateFields value={modelLimits} onChange={setModelLimits} compact />
          {/* These two save and clear one model's limit on this key and nothing
              else, so they stay in the panel: the operator may have a replacement
              key typed above, and closing would discard it. */}
          <div className="button-row">
            <Button
              type="button"
              variant="quiet"
              disabled={limitBusy !== null}
              onClick={() => {
                setLimitBusy("save");
                void api(`/api/admin/credentials/${credential.id}/model-limits/${selectedModel}`, { method: "PUT", json: modelLimits })
                  .then(() => {
                    notify(`Model limit saved on ${credential.label}.`);
                    onRefresh();
                  })
                  .catch((caught) => notify(errorMessage(caught), "danger"))
                  .finally(() => setLimitBusy(null));
              }}
            >
              {limitBusy === "save" ? "Saving…" : "Save model limit"}
            </Button>
            {credential.model_limits[selectedModel] && (
              <Button
                type="button"
                variant="quiet"
                disabled={limitBusy !== null}
                onClick={() => {
                  setLimitBusy("clear");
                  void api(`/api/admin/credentials/${credential.id}/model-limits/${selectedModel}`, { method: "DELETE" })
                    .then(() => {
                      notify(`${credential.label} is back on the shared key limit for this route.`);
                      onRefresh();
                    })
                    .catch((caught) => notify(errorMessage(caught), "danger"))
                    .finally(() => setLimitBusy(null));
                }}
              >
                {limitBusy === "clear" ? "Clearing…" : "Use shared limit"}
              </Button>
            )}
          </div>
        </fieldset>
      )}
      <div className="sheet-actions">
        <span />
        <Button type="submit" disabled={busy}>{busy ? "Working…" : inspection?.valid ? credential ? "Save API key & routes" : "Add API key & routes" : checkProtocol ? "Check and save" : "Load models and save"}</Button>
      </div>
      </form>
    </Sheet>
  );
}

// CredentialBalanceFields records how much credit sits on one API key. The
// balance is optional on purpose: most installs never track it, and a blank
// field has to keep meaning "untracked" rather than "empty".
function CredentialBalanceFields({ credential, balance, onBalanceChange, resetSpend, onResetSpendChange }: {
  credential?: Credential;
  balance: string;
  onBalanceChange: (value: string) => void;
  resetSpend: boolean;
  onResetSpendChange: (value: boolean) => void;
}) {
  const spent = credential?.balance_spent_usd ?? 0;
  const tracked = balance.trim() !== "";
  const parsed = Number(balance.trim());
  const remaining = tracked && Number.isFinite(parsed) ? Math.max(0, parsed - (resetSpend ? 0 : spent)) : null;
  // Save rejects an unusable figure with a toast, which is gone before the
  // operator looks back at the field. The field says what is wrong itself, and
  // the message is bound to the input so it reaches assistive tech too.
  const invalid = balanceInvalid(balance);
  const errorID = useId();

  return (
    <fieldset>
      <legend>API key balance</legend>
      <p className="fieldset-note">
        Optional. Record the credit on this key and Rotakey subtracts the estimated cost of every request it serves.
        A key that is out of balance is skipped by the router, so traffic moves to your other keys instead of failing upstream.
        Leave it blank to not track a balance on this key.
      </p>
      <div className="field-pair">
        <label className="field">
          <span>Balance <small>USD</small></span>
          <input
            type="number" min="0" step="0.01" inputMode="decimal" placeholder="Not tracked"
            value={balance} onChange={(event) => onBalanceChange(event.target.value)}
            aria-invalid={invalid ? true : undefined}
            aria-describedby={invalid ? errorID : undefined}
          />
        </label>
        {credential && (
          <label className="field">
            <span>Spent so far <small>estimated</small></span>
            {/* readOnly, not disabled: a disabled field is skipped by the tab
                order, so the figure could not be read by keyboard at all. */}
            <input value={formatUSD(spent)} readOnly tabIndex={0} />
          </label>
        )}
      </div>
      {invalid && (
        <div id={errorID}>
          <InlineNotice tone="danger">Enter the balance as a positive USD amount, or leave it blank to stop tracking it.</InlineNotice>
        </div>
      )}
      {remaining !== null && (
        <p className="fieldset-note">
          Remaining after this change: <strong>{formatUSD(remaining)}</strong>
          {remaining <= 0 && " · this key will stop receiving traffic."}
        </p>
      )}
      {credential && spent > 0 && (
        <Toggle
          checked={resetSpend}
          onChange={onResetSpendChange}
          label="Reset the spend counter"
          description={`Use this after topping the key up upstream. Clears the recorded ${formatUSD(spent)} so the new balance starts fresh.`}
        />
      )}
    </fieldset>
  );
}

function ModelImportForm({ provider, knownRoutes, onClose, onComplete, notify }: { provider: Provider; knownRoutes: ModelRoute[]; onClose: () => void; onComplete: (message: string) => void; notify: (message: string, tone?: "success" | "danger") => void }) {
  const api = useProviderAPI();
  const [inspection, setInspection] = useState<CredentialInspection | null>(null);
  const [selected, setSelected] = useState<Record<string, string>>({});
  const [removedIDs, setRemovedIDs] = useState<Set<string>>(() => new Set());
  const [busy, setBusy] = useState(false);

  // Discovery is refetched by the Reload button and once on open, so it is a
  // memoised callback the effect can honestly depend on.
  const load = useCallback(async () => {
    setBusy(true);
    setInspection(null);
    setSelected({});
    setRemovedIDs(new Set());
    try {
      const result = await api<CredentialInspection>(`/api/admin/providers/${provider.id}/models/discover`, {
        method: "POST",
        json: {}
      });
      setInspection(result);
      if (!result.valid) notify(result.warning || discoveryFailed, "danger");
    } catch (caught) {
      notify(errorMessage(caught), "danger");
    } finally {
      setBusy(false);
    }
  }, [provider.id, notify]);

  useEffect(() => { void load(); }, [load]);

  const autoFixAliases = async () => {
    setBusy(true);
    try {
      const result = await api<{ rewritten: number; removed: number; conflicts: string[] }>("/api/admin/models/aliases/normalize", {
        method: "POST",
        json: {}
      });
      const details = [
        result.rewritten ? `${result.rewritten} aliases fixed` : "",
        result.removed ? `${result.removed} duplicate routes consolidated` : "",
        result.conflicts.length ? `${result.conflicts.length} unsafe collisions left unchanged` : ""
      ].filter(Boolean);
      onComplete(`Automatic alias repair finished · ${details.join(" · ") || "everything was already consistent"}.`);
    } catch (caught) {
      notify(errorMessage(caught), "danger");
    } finally {
      setBusy(false);
    }
  };

  const save = async () => {
    const routes = routeInputsFromSelection(selected, new Set((inspection?.models ?? []).map((model) => model.id)), inspection?.models ?? []);
    if (routes.length === 0 && removedIDs.size === 0) {
      notify("Select a new model or uncheck an existing route.", "danger");
      return;
    }
    setBusy(true);
    try {
      const result = await api<{ created: number; skipped: number; removed: number }>(`/api/admin/providers/${provider.id}/models/bulk`, {
        method: "POST",
        json: { models: routes, remove_ids: [...removedIDs] }
      });
      const changes = [
        result.created ? `${result.created} enabled` : "",
        result.removed ? `${result.removed} removed` : "",
        result.skipped ? `${result.skipped} duplicate${result.skipped === 1 ? "" : "s"} consolidated` : ""
      ].filter(Boolean);
      onComplete(`Model routes updated · ${changes.join(" · ") || "no changes"}.`);
    } catch (caught) {
      notify(errorMessage(caught), "danger");
    } finally {
      setBusy(false);
    }
  };

  return (
    <Sheet
      title="Load provider models"
      eyebrow={provider.name}
      onClose={onClose}
      wide
      dirty={Object.keys(selected).length > 0 || removedIDs.size > 0}
      discardMessage="Close this panel? The model route changes have not been saved yet."
    >
      <div className="validation-action">
        <div><strong>Provider model catalog</strong><small>Tries healthy API keys first and automatically falls back when one cannot load the catalog.</small></div>
        <Button variant="quiet" disabled={busy} onClick={() => void load()}><RefreshCw size={14} aria-hidden="true" /> Reload</Button>
      </div>
      {busy && !inspection && <PageSkeleton />}
      {inspection && (
        <InlineNotice tone={inspection.models.length > 0 ? "success" : inspection.valid ? "warning" : "danger"}>
          {inspection.models.length > 0
            ? `${inspection.models.length} models loaded${inspection.credential_label ? ` using ${inspection.credential_label}` : ""} in ${inspection.latency_ms} ms.${inspection.auto_recovered ? ` Rotakey recovered after trying ${inspection.credential_tries} keys.` : ""}`
            : inspection.warning || discoveryFailed}
        </InlineNotice>
      )}
      {inspection?.recovery_steps && inspection.recovery_steps.length > 0 && (
        <div className="catalog-recovery" role="status">
          <Wrench size={16} aria-hidden="true" />
          <div><strong>Automatic recovery</strong>{inspection.recovery_steps.map((step) => <small key={step}>{step}</small>)}</div>
        </div>
      )}
      {inspection && (inspection.models.length > 0 || provider.models.length > 0) && (
        <ModelCatalog
          provider={provider}
          models={inspection.models}
          existing={provider.models}
          knownRoutes={knownRoutes}
          selected={selected}
          onChange={setSelected}
          removedIDs={removedIDs}
          onRemovedChange={setRemovedIDs}
          onAutoFixAliases={autoFixAliases}
          autoFixDisabled={busy || Object.keys(selected).length > 0 || removedIDs.size > 0}
        />
      )}
      <div className="sheet-actions"><span /><Button disabled={busy || !inspection || (Object.keys(selected).length === 0 && removedIDs.size === 0)} onClick={() => void save()}>{busy ? "Saving…" : `Save ${Object.keys(selected).length + removedIDs.size} change${Object.keys(selected).length + removedIDs.size === 1 ? "" : "s"}`}</Button></div>
    </Sheet>
  );
}

function ModelCatalog({
  provider,
  models,
  existing,
  knownRoutes = existing,
  selected,
  onChange,
  removedIDs,
  onRemovedChange,
  onAutoFixAliases,
  autoFixDisabled = false
}: {
  provider: Pick<Provider, "slug">;
  models: DiscoveredModel[];
  existing: ModelRoute[];
  knownRoutes?: ModelRoute[];
  selected: Record<string, string>;
  onChange: (selected: Record<string, string>) => void;
  removedIDs?: Set<string>;
  onRemovedChange?: (removed: Set<string>) => void;
  onAutoFixAliases?: () => Promise<void>;
  autoFixDisabled?: boolean;
}) {
  const [query, setQuery] = useState("");
  const [manualModel, setManualModel] = useState("");
  const routingMode = useRoutingMode();
  const existingIDs = useMemo(() => new Set(existing.map((model) => model.upstream_model)), [existing]);
  const catalogModels = useMemo(() => {
    const known = new Map(models.map((model) => [model.id, model]));
    existing.forEach((route) => {
      if (!known.has(route.upstream_model)) known.set(route.upstream_model, { id: route.upstream_model, owned_by: "No longer in provider catalog" });
    });
    Object.keys(selected).forEach((id) => { if (!known.has(id)) known.set(id, { id, owned_by: "Manual model ID" }); });
    return [...known.values()];
  }, [models, existing, selected]);
  const visible = catalogModels.filter((model) => {
    const needle = query.trim().toLowerCase();
    return !needle || model.id.toLowerCase().includes(needle) || model.owned_by?.toLowerCase().includes(needle);
  });
  const selectable = visible.filter((model) => !existingIDs.has(model.id));
  const selectedCount = Object.keys(selected).length;
  const removedCount = removedIDs?.size ?? 0;
  const selectedVisibleCount = selectable.filter((model) => selected[model.id] !== undefined).length;
  const allVisibleSelected = selectable.length > 0 && selectedVisibleCount === selectable.length;
  const manualNoteID = useId();
  const manualModelNote = (() => {
    const typed = manualModel.trim();
    if (!typed) return "";
    if (existingIDs.has(typed)) return "This model is already routed on this provider.";
    if (selected[typed] !== undefined) return "This model is already in the selection below.";
    return "";
  })();
  const toggleVisible = (checked: boolean) => {
    const next = { ...selected };
    for (const model of selectable) {
      if (checked) next[model.id] = next[model.id] || automaticPublicAlias(provider.slug, model.id, routingMode, knownRoutes);
      else delete next[model.id];
    }
    onChange(next);
  };
  return (
    <section className="model-catalog">
      <header>
        <div><strong>Select models to route</strong><small>{selectedCount} new · {existingIDs.size - removedCount} kept{removedCount ? ` · ${removedCount} will be removed` : ""}</small></div>
        <div className="button-row">
          {routingMode === "model" && onAutoFixAliases && (
            <Button type="button" variant="quiet" disabled={autoFixDisabled} onClick={() => void onAutoFixAliases()}><Wrench size={14} aria-hidden="true" /> Auto-fix all aliases</Button>
          )}
          {selectedCount > 0 && <Button type="button" variant="quiet" onClick={() => onChange({})}>Clear all selected</Button>}
        </div>
      </header>
      {routingMode === "model" && (
        <p className="fieldset-note">Similar provider model IDs automatically reuse one public alias. Dated or differently-cased duplicates are consolidated when saved.</p>
      )}
      <label className="catalog-search">
        <Search size={15} aria-hidden="true" />
        {/* The label wraps only an icon, so the field needs its own name. */}
        <input value={query} onChange={(event) => setQuery(event.target.value)} placeholder="Filter model IDs" aria-label="Filter model IDs" />
      </label>
      <label className="catalog-select-all">
        <input type="checkbox" checked={allVisibleSelected} disabled={selectable.length === 0} onChange={(event) => toggleVisible(event.target.checked)} />
        <span>
          <strong>{query.trim() ? "Select all search results" : "Select all loaded models"}</strong>
          <small>{selectedVisibleCount}/{selectable.length} available results selected{existingIDs.size ? ` · ${existingIDs.size} already routed` : ""}</small>
        </span>
      </label>
      <div className="manual-model-entry">
        {/* A typed id that is already routed, or already in the selection, used to
            leave the button dead with nothing said. The note states which of the two
            it is, and is bound to the input so it is announced too. It sits below
            both controls rather than inside the label, so appearing does not push
            the button out of line with the field. */}
        <label className="field">
          <span>Manual model ID <small>Use this when the provider does not expose a model catalog</small></span>
          <input
            value={manualModel}
            onChange={(event) => setManualModel(event.target.value)}
            placeholder="claude-model-id"
            aria-invalid={manualModelNote ? true : undefined}
            aria-describedby={manualModelNote ? manualNoteID : undefined}
          />
        </label>
        <Button type="button" variant="quiet" disabled={!manualModel.trim() || Boolean(manualModelNote)} onClick={() => {
          const upstream = manualModel.trim();
          if (!upstream) return;
          onChange({ ...selected, [upstream]: automaticPublicAlias(provider.slug, upstream, routingMode, knownRoutes) });
          setManualModel("");
        }}><Plus size={14} aria-hidden="true" /> Add model ID</Button>
        {manualModelNote && <small className="field-error manual-model-entry__note" id={manualNoteID}>{manualModelNote}</small>}
      </div>
      <div className="model-catalog__list">
        {visible.map((model) => {
          const existingRoute = existing.find((route) => route.upstream_model === model.id);
          const alreadyRouted = Boolean(existingRoute);
          const removing = Boolean(existingRoute && removedIDs?.has(existingRoute.id));
          const checked = (alreadyRouted && !removing) || selected[model.id] !== undefined;
          return (
            <div className={`catalog-model ${alreadyRouted ? "is-existing" : ""}`} key={model.id}>
              <label>
                <input
                  type="checkbox"
                  checked={checked}
                  disabled={alreadyRouted && !onRemovedChange}
                  onChange={(event) => {
                    if (existingRoute && onRemovedChange) {
                      const next = new Set(removedIDs ?? []);
                      if (event.target.checked) next.delete(existingRoute.id);
                      else next.add(existingRoute.id);
                      onRemovedChange(next);
                      return;
                    }
                    const next = { ...selected };
                    if (event.target.checked) next[model.id] = automaticPublicAlias(provider.slug, model.id, routingMode, knownRoutes);
                    else delete next[model.id];
                    onChange(next);
                  }}
                />
                <span><code>{model.id}</code><small>{removing ? "Will be removed" : alreadyRouted ? (model.owned_by === "No longer in provider catalog" ? "Routed · missing from current catalog" : "Already routed") : model.owned_by || "Provider model"}</small></span>
              </label>
              {!alreadyRouted && selected[model.id] !== undefined && (
                <label className="catalog-alias">
                  <span>Public alias</span>
                  {/* Every row repeats this label, so the model it belongs to goes
                      in the accessible name — otherwise a screen reader hears
                      "Public alias" once per selected model with no distinction. */}
                  <input
                    value={selected[model.id]}
                    onChange={(event) => onChange({ ...selected, [model.id]: event.target.value })}
                    aria-label={`Public alias for ${model.id}`}
                  />
                </label>
              )}
            </div>
          );
        })}
        {visible.length === 0 && <p className="inline-empty">No provider models match this filter.</p>}
      </div>
    </section>
  );
}

/** The three states the server understands by name. Every other value it accepts
 *  is a status code, which is typed rather than picked. */
const statusPresets: ReadonlyArray<readonly [string, string]> = [
  ["", "All"],
  ["running", "Running"],
  ["queued", "Queued"],
  ["errors", "Errors"]
];

function LogsPage({onBack}: {onBack?: () => void} = {}) {
  const api = useProviderAPI();
  const deal = useDeal();
  const listKeys = useListKeys();
  const filterField = useRef<HTMLInputElement | null>(null);
  useFilterHotkey(filterField);
  const [logs, setLogs] = useState<RequestLog[]>([]);
  // Both filters live in the address bar so a filtered view is a link. They
  // replace rather than push: a filter is refined by typing, and one history
  // entry per keystroke would bury the page the operator arrived from.
  const [query, setQuery] = useURLState("q", "replace");
  const [status, setStatus] = useURLState("status", "replace");
  // What the code box shows, which is not the same as what the list is filtered
  // on: a deep link arrives with the code already applied, and a half-typed one
  // is not applied at all.
  const [codeDraft, setCodeDraft] = useState(() => {
    const initial = new URLSearchParams(location.search).get("status") || "";
    return /^\d{3}$/.test(initial) ? initial : "";
  });
  const [loading, setLoading] = useState(true);
  const [error, setError] = useState("");
  // Only the id is state. Holding the whole record meant the two-second poll
  // handed back a new object every tick, which re-rendered the inspector and
  // re-fired the body decrypt thirty times a minute.
  const [selectedID, setSelectedID] = useState<string | null>(null);
  const [bodies, setBodies] = useState<{ request: string | null; response: string | null } | null>(null);
  const [bodiesError, setBodiesError] = useState("");
  const [bodyAttempt, setBodyAttempt] = useState(0);
  const [attemptsOpen, setAttemptsOpen] = useState(false);
  const [bodiesOpen, setBodiesOpen] = useState(false);
  const [logInspectorOpen, setLogInspectorOpen] = useState(false);
  // The list is the newest 100 rows and it reloads every two seconds, so on a busy
  // gateway the request being read scrolls out of the window while it is open. The
  // inspector used to close itself at that moment, mid-sentence. It now keeps the
  // last copy of the record it was showing and says the row has left the list, so
  // reading a failure is not a race against traffic.
  const [detached, setDetached] = useState<RequestLog | null>(null);
  // Below 900px the inspector covers the log list, so it behaves as an overlay:
  // focus moves in, Tab stays inside, Escape closes, focus returns to the row.
  const inspectorFloating = useMediaQuery("(max-width: 900px)");
  const logDrawer = useDrawerOverlay({
    open: logInspectorOpen,
    active: inspectorFloating,
    onClose: () => setLogInspectorOpen(false)
  });
  const generation = useRef(0);
  // Typing filters the list server-side, so the request is held back until the
  // operator pauses. Without the delay every keystroke was its own round trip
  // and a slow reply for "gpt" could land on top of the reply for "gpt-4".
  const [debouncedQuery, setDebouncedQuery] = useState(query);
  useEffect(() => {
    const timer = window.setTimeout(() => setDebouncedQuery(query), 250);
    return () => window.clearTimeout(timer);
  }, [query]);
  // The list polls every two seconds, so a backend outage must not raise a toast
  // per tick. The banner states it once and the poll keeps trying quietly.
  const load = useCallback(async (silent = false) => {
    const mine = ++generation.current;
    if (!silent) setLoading(true);
    try {
      const result = await api<{ logs: RequestLog[] }>(`/api/admin/logs?limit=100&q=${encodeURIComponent(debouncedQuery)}&status=${encodeURIComponent(status)}`);
      if (mine !== generation.current) return;
      const normalized = (result.logs ?? []).map((log) => ({
        ...log,
        attempts: log.attempts ?? [],
        routing_decisions: log.routing_decisions ?? [],
      }));
      setLogs(normalized);
      setError("");
    } catch (caught) {
      if (mine !== generation.current) return;
      setError(errorMessage(caught));
    } finally {
      if (!silent && mine === generation.current) setLoading(false);
    }
  }, [debouncedQuery, status]);
  // The poll reads the newest `load` from a ref, so the two-second cadence is not
  // torn down and restarted on every keystroke.
  const loadRef = useRef(load);
  loadRef.current = load;
  useEffect(() => {
    void load();
  }, [load]);
  // Changing a filter is a request for a different list, so the open request is let
  // go rather than held as one that aged out — it did not age out, it stopped
  // matching what was asked for.
  useEffect(() => {
    setSelectedID(null);
    setDetached(null);
    setLogInspectorOpen(false);
  }, [debouncedQuery, status]);
  useEffect(() => {
    const timer = window.setInterval(() => void loadRef.current(true), 2000);
    return () => {
      window.clearInterval(timer);
      generation.current += 1;
    };
  }, []);
  const listed = useMemo(() => logs.find((log) => log.id === selectedID) ?? null, [logs, selectedID]);
  // A row that aged out is still shown, from the copy kept when it was last in the
  // list. `detached` is only consulted for the id currently selected, so it cannot
  // resurrect a previous selection.
  const selected = listed ?? (detached && detached.id === selectedID ? detached : null);
  useTitleDetail(selected?.request_id ?? "");
  const timing = selected?.attempts?.[selected.attempts.length - 1]?.stream_timing;
  const agedOut = selected !== null && listed === null;
  useEffect(() => {
    if (listed) setDetached(listed);
  }, [listed]);
  useEffect(() => {
    setBodies(null);
    setBodiesError("");
    setAttemptsOpen(Boolean(selected && selected.status_code >= 400 && selected.attempts.length));
    setBodiesOpen(false);
  }, [selectedID]);
  useEffect(() => {
    if (!selectedID || !bodiesOpen) return;
    let ignore = false;
    void api<{ request: string | null; response: string | null }>(`/api/admin/logs/${selectedID}/bodies`)
      .then((result) => {
        if (ignore) return;
        setBodies(result);
        setBodiesError("");
      })
      .catch((caught) => {
        if (!ignore) setBodiesError(errorMessage(caught));
      });
    return () => { ignore = true; };
  }, [selectedID, bodiesOpen, bodyAttempt]);

  return (
    <div className="resource-page log-page">
      <PageHeader eyebrow="Live request evidence" title={deal ? "Deal requests" : "Requests"} description="Running requests update every two seconds. Completed metadata is retained; bodies appear only where encrypted capture is enabled." actions={<div className="button-row">{deal && <Button variant="quiet" onClick={onBack}>Deal providers</Button>}<Button variant="quiet" onClick={() => void load()}><RefreshCw size={15} aria-hidden="true" /> Refresh</Button></div>} />
      {error && (
        <InlineNotice tone="danger">
          {error} The list keeps retrying every two seconds.{" "}
          <button className="link-button" onClick={() => void load()}>Try again</button>
        </InlineNotice>
      )}
      <div className="ide-resource-workbench log-workbench">
        <section className="ide-resource-list" aria-label="Request logs" inert={inspectorFloating && logInspectorOpen && Boolean(selected)}>
          <div className="ide-filter log-filter">
            <Search size={14} aria-hidden="true" />
            <label>
              <span className="sr-only">Search logs</span>
              <input ref={filterField} aria-label="Search logs" placeholder="Request ID or model alias" value={query} onChange={(e) => setQuery(e.target.value)} />
            </label>
            {/* The picker used to be a dropdown listing twelve status codes, and a
                provider can return any of them. A link to ?status=409 selected
                nothing, so the control read "All statuses" while the list was in
                fact filtered — and there was no way to pick 409 by hand. The three
                states a request can be in are buttons; every code is typed. */}
            <div className="log-status-filter" role="group" aria-label="Filter by status">
              {statusPresets.map(([value, label]) => (
                <button
                  key={value || "all"}
                  type="button"
                  className={status === value ? "is-active" : ""}
                  aria-pressed={status === value}
                  onClick={() => { setCodeDraft(""); setStatus(value); }}
                >
                  {label}
                </button>
              ))}
              <label>
                <span className="sr-only">HTTP status code</span>
                <input
                  inputMode="numeric"
                  maxLength={3}
                  placeholder="Code"
                  aria-label="HTTP status code"
                  value={codeDraft}
                  onChange={(e) => {
                    const digits = e.target.value.replace(/\D/g, "").slice(0, 3);
                    setCodeDraft(digits);
                    // A half-typed "4" is not a status code. The list keeps showing
                    // what it has until three digits are in, or until the box is
                    // emptied — which means "no code filter", not "filter on zero".
                    if (digits === "") setStatus("");
                    else if (digits.length === 3) setStatus(digits);
                  }}
                />
              </label>
            </div>
          </div>
          {/* Column labels for the eye only. Each row below is a button, not a
              table row, so the labels cannot be associated as real headers —
              instead every row states its own values in its accessible name. */}
          <header aria-hidden="true"><span>Request</span><span>Model / route</span><span>Status</span><span>Latency</span><span /></header>
          <div className="log-resource-rows" onKeyDown={listKeys}>
            {loading ? (
              <PageSkeleton />
            ) : logs.length === 0 ? (
              query || status ? (
                <EmptyState
                  level={2}
                  title="No requests match these filters"
                  description="Nothing in the retained window matches the search or status you picked."
                  action={<Button variant="quiet" onClick={() => { setQuery(""); setStatus(""); setCodeDraft(""); }}>Clear filters</Button>}
                />
              ) : (
                <EmptyState level={2} title="No requests yet" description="Send a request through /v1 and it appears here within two seconds." />
              )
            ) : logs.map((log) => (
              <button
                key={log.id}
                data-row
                className={`${selectedID === log.id ? "is-selected" : ""}${log.running ? " is-running" : ""}`}
                aria-current={selectedID === log.id}
                aria-label={`${log.model_alias} via ${log.provider_name}, ${log.state === "queued" ? "queued" : log.running ? "still running" : `HTTP ${log.status_code}`}, ${log.latency_ms} ms, at ${formatClockTime(log.created_at)}`}
                onClick={() => { setSelectedID(log.id); setLogInspectorOpen(true); }}
              >
                <span aria-hidden="true">
                  <StatusDot state={log.running || log.state === "queued" ? "unknown" : log.status_code >= 500 ? "exhausted" : log.status_code >= 400 ? "partial" : "healthy"} />
                  <strong>{formatClockTime(log.created_at)}</strong>
                  <small>{log.request_id}</small>
                </span>
                <span aria-hidden="true"><code title={log.model_alias}>{log.model_alias}</code><small title={`${log.provider_name} · ${routingStageLabel(log)}${log.error_code ? ` · ${log.error_code}` : ""}`}>{log.provider_name} · {routingStageLabel(log)}{log.error_code ? ` · ${log.error_code}` : ""}</small></span>
                <strong aria-hidden="true" className={`status-code status-code--${log.running || log.state === "queued" ? "running" : log.status_code >= 500 ? "fault" : log.status_code >= 400 ? "warning" : "healthy"}`}>{log.state === "queued" ? "Queued" : log.state === "cancelled" ? "Cancelled" : log.state === "timeout" ? "Timeout" : log.running ? "Run" : log.status_code}</strong>
                <small aria-hidden="true">{log.latency_ms} ms</small>
                <ChevronRight size={13} aria-hidden="true" />
              </button>
            ))}
          </div>
        </section>
        {selected ? (
          <aside className={`ide-resource-inspector log-resource-inspector${logInspectorOpen ? " is-open" : ""}`} ref={logDrawer as React.Ref<HTMLElement>} tabIndex={-1}>
            <header className="ide-inspector-titlebar">
              <div><span>{selected.endpoint} · {selected.state === "queued" ? "Queued" : selected.running ? "Running" : `HTTP ${selected.status_code}`}</span><h2 title={selected.request_id}>{selected.request_id}</h2><code title={selected.model_alias}>{selected.model_alias}</code></div>
              <div className="button-row"><strong className={`status-code status-code--${selected.running || selected.state === "queued" ? "running" : selected.status_code >= 500 ? "fault" : selected.status_code >= 400 ? "warning" : "healthy"}`}>{selected.state === "queued" ? "Queued" : selected.state === "cancelled" ? "Cancelled" : selected.state === "timeout" ? "Timeout" : selected.running ? "Running" : selected.status_code}</strong><button className="console-icon resource-inspector-close" onClick={() => setLogInspectorOpen(false)} aria-label="Close log inspector"><X size={15} aria-hidden="true" /></button></div>
            </header>
            {/* Label-then-value pairs read in order, so the pairing is already clear;
                the list role is what gives the group a count and lets a screen
                reader step between the four rather than through loose text. */}
            <div className="log-detail-grid" role="list">
              <div role="listitem"><span>Provider</span><strong>{selected.provider_name}</strong></div>
              <div role="listitem"><span>Served by</span><strong>{routingStageLabel(selected)}</strong></div>
              <div role="listitem"><span>Latency</span><strong>{selected.latency_ms} ms</strong></div>
              {/* A request that reported no usage is not a request that used no
                  tokens: a streamed reply carries a count only when the provider
                  sends a usage frame, and a request that failed never got one.
                  "0 in · 0 out" states a measurement that was never taken. */}
              <div role="listitem"><span>Tokens</span>{timing && !timing.output_reported && !selected.output_tokens
                ? <strong>{selected.input_tokens ? "~" + formatCompact(selected.input_tokens) + " in · " : ""}Output not reported</strong>
                : selected.input_tokens || selected.output_tokens
                ? <strong title={`${selected.input_tokens} input · ${selected.output_tokens} output`}>{formatCompact(selected.input_tokens)} in · {formatCompact(selected.output_tokens)} out</strong>
                : <strong title="The provider reported no token usage for this request.">Not reported</strong>}</div>
            </div>
            {timing && <StreamDiagnostics timing={timing} />}
            {agedOut && (
              <InlineNotice>
                This request has scrolled out of the newest 100, so it is no longer in the list. What is shown here is the last reading of it.
              </InlineNotice>
            )}
            {selected.state === "queued" ? <InlineNotice>Queued · position {selected.queue_position ?? "—"} · {selected.wait_reason ?? "waiting for capacity"}. Waited {((selected.queue_wait_ms ?? 0) / 1000).toFixed(1)}s. Runs automatically unless the client cancels.</InlineNotice> : selected.running ? <InlineNotice>{selected.wait_reason || "Request is running"}. This inspector will switch to the final status automatically.</InlineNotice> : selected.status_code >= 400 && <LogDiagnosis log={selected} />}
            {(selected.queue_wait_ms ?? 0) > 0 && <p>Queue wait: {((selected.queue_wait_ms ?? 0) / 1000).toFixed(1)}s · Processing: {(Math.max(0, selected.latency_ms - (selected.queue_wait_ms ?? 0)) / 1000).toFixed(1)}s</p>}
            {deal ? <DealBillingUsage requestID={selected.request_id} running={selected.running || selected.state === "queued"} /> : <OpenRouterUsage requestID={selected.request_id} running={selected.running || selected.state === "queued"} />}
            <RepairHistory requestID={selected.request_id} />
            <section className={`inspector-disclosure log-disclosure${attemptsOpen ? " is-open" : ""}`}>
              <button type="button" onClick={() => setAttemptsOpen((current) => !current)} aria-expanded={attemptsOpen}><ChevronDown size={14} aria-hidden="true" /><span><strong>Routing attempts</strong><small>{selected.attempts.length} recorded</small></span></button>
              {attemptsOpen && <div className="attempt-list">{selected.attempts.length ? selected.attempts.map((attempt, index) => <div key={`${attempt.credential_id}-${index}`}><span>{index + 1}</span><strong>{attempt.credential_label}</strong><code>{attemptSummary(attempt)}</code><small>{attempt.duration_ms} ms</small>{attempt.error_message && <p>{attempt.error_message}</p>}</div>) : <p className="console-empty">No upstream attempt was needed.</p>}</div>}
            </section>
            {!selected.running && selected.state !== "queued" && selected.body_captured ? (
              <section className={`inspector-disclosure log-disclosure${bodiesOpen ? " is-open" : ""}`}>
                <button type="button" onClick={() => setBodiesOpen((current) => !current)} aria-expanded={bodiesOpen}><ChevronDown size={14} aria-hidden="true" /><span><strong>Encrypted bodies</strong><small>{selected.body_truncated ? "captured · truncated" : "captured"}</small></span></button>
                {bodiesOpen && (bodiesError ? (
                  <InlineNotice tone="danger">{bodiesError}{" "}<button className="link-button" onClick={() => { setBodiesError(""); setBodyAttempt((n) => n + 1); }}>Try again</button></InlineNotice>
                ) : (
                  <div className="body-grid"><section><h3>Request {selected.body_truncated && <small>truncated</small>}</h3><pre>{bodies ? bodies.request ?? "No captured request body." : "Decrypting…"}</pre></section><section><h3>Response {selected.body_truncated && <small>truncated</small>}</h3><pre>{bodies ? bodies.response ?? "No captured response body." : "Decrypting…"}</pre></section></div>
                ))}
              </section>
            ) : !selected.running && selected.state !== "queued" && <InlineNotice>Body capture was off for this model route. Only metadata is available.</InlineNotice>}
          </aside>
        ) : (
          <aside className="ide-resource-inspector ide-resource-inspector--empty">
            <FileClock size={20} aria-hidden="true" /><strong>Select a request</strong><p>Inspect routing attempts, token usage, latency and optional encrypted bodies.</p>
          </aside>
        )}
      </div>
    </div>
  );
}

function StreamDiagnostics({ timing }: { timing: NonNullable<RequestLog["attempts"][number]["stream_timing"]> }) {
  const elapsed = (ms: number) => ms < 1000 ? ms + " ms" : (ms / 1000).toFixed(2) + " s";
  const reasoningOnly = timing.reasoning_ms != null && timing.text_ms == null && timing.tool_ms == null;
  return (
    <div>
      <p>Last attempt · Headers {elapsed(timing.headers_ms)}
        {timing.reasoning_ms != null && " · First reasoning " + elapsed(timing.reasoning_ms)}
        {timing.text_ms != null && " · First text " + elapsed(timing.text_ms)}
        {timing.tool_ms != null && " · First tool call " + elapsed(timing.tool_ms)}
        {timing.finish && " · Finish " + timing.finish}
      </p>
      {timing.headers_ms >= 30000 && <p>Upstream headers took at least 30 seconds. This wait occurred before streaming.</p>}
      {reasoningOnly && timing.finish === "length" && <p>Reasoning reached the output limit before any text or tool call arrived.</p>}
      {timing.tool_ms != null && timing.text_ms == null && <p>The model returned a tool call without visible text.</p>}
    </div>
  );
}

function LogDiagnosis({ log }: { log: RequestLog }) {
  const decisions = log.routing_decisions ?? [];
  const failedAttempts = (log.attempts ?? []).filter((attempt) => attempt.error || attempt.status_code >= 400);
  return (
    <section className="log-diagnosis" aria-label="Automatic failure diagnosis">
      <header>
        <AlertTriangle size={15} aria-hidden="true" />
        <span><small>Automatic diagnosis</small><strong>{logErrorTitle(log)}</strong></span>
        <code>{log.error_code || `http_${log.status_code}`}</code>
      </header>
      <div className="log-diagnosis__rows">
        {decisions.map((decision, index) => (
          <div key={`${decision.credential_id || "route"}-${decision.dimension || decision.reason}-${index}`}>
            <span className="log-diagnosis__marker">{index + 1}</span>
            <span>
              <strong>{decision.credential_label || "Routing pool"}</strong>
              <p>{routingDecisionMessage(decision)}</p>
            </span>
            <small>{decision.reset_at ? <>reset <LiveResetTime value={decision.reset_at} /></> : decision.scope ? limitScopeLabel(decision.scope) : "routing"}</small>
          </div>
        ))}
        {failedAttempts.map((attempt, index) => (
          <div key={`attempt-${attempt.credential_id}-${index}`}>
            <span className="log-diagnosis__marker">{decisions.length + index + 1}</span>
            <span>
              <strong>{attempt.credential_label || "Upstream"} · {attempt.status_code ? `HTTP ${attempt.status_code}` : attempt.error}</strong>
              <p>{attempt.error_message || humanizeErrorCode(attempt.error || log.error_code || "upstream_error")}</p>
            </span>
            <small>{attempt.failure_phase === "before_upstream_headers"
              ? (attempt.stream ? "stream not started" : "no response headers")
              : attempt.failure_phase === "stream" ? "stream started" : (attempt.retryable ? "retryable" : "final")
            } · {attempt.duration_ms} ms</small>
          </div>
        ))}
        {decisions.length === 0 && failedAttempts.length === 0 && (
          <div>
            <span className="log-diagnosis__marker">!</span>
            <span><strong>Gateway decision</strong><p>{log.error_message || humanizeErrorCode(log.error_code || `http_${log.status_code}`)}</p></span>
            <small>metadata</small>
          </div>
        )}
        {/* The message the caller actually received. It used to appear only when
            there were no attempts and no routing decisions to list, so on every
            failure with a cause the one sentence the operator is being asked about
            — the text in their own application's error — was the one thing missing. */}
        {log.error_message && (decisions.length > 0 || failedAttempts.length > 0) && (
          <div>
            <span className="log-diagnosis__marker">→</span>
            <span><strong>Final error</strong><p>{log.error_message}</p></span>
            <small>HTTP {log.status_code}</small>
          </div>
        )}
      </div>
    </section>
  );
}

function routingDecisionMessage(decision: RequestLog["routing_decisions"][number]) {
  const scope = decision.scope === "model" ? "Model" : "Shared";
  const dimension = decision.dimension?.toUpperCase();
  if (decision.reason === "cooldown") {
    return `Key is cooling down${decision.retry_after_ms ? ` for ${formatDuration(decision.retry_after_ms)}` : ""}.`;
  }
  if (decision.reason === "tpr_exceeded") {
    return `${scope} TPR allows ${formatCompact(decision.limit || 0)} tokens, but this request reserved ${formatCompact(decision.required || 0)}.`;
  }
  if (decision.reason === "limit_exhausted") {
    return `${scope} ${dimension}: ${formatCompact(decision.used || 0)} used + ${formatCompact(decision.required || 0)} required exceeds ${formatCompact(decision.limit || 0)}; ${formatCompact(decision.remaining || 0)} remained.`;
  }
  if (decision.reason === "quarantined") return "The provider rejected this API key; re-check or replace it.";
  if (decision.reason === "disabled") return "This API key is disabled and cannot receive traffic.";
  return humanizeErrorCode(decision.reason);
}

function logErrorTitle(log: RequestLog) {
  if (log.routing_decisions?.length) return "No API key passed every routing constraint";
  if (log.attempts?.some((attempt) => attempt.status_code >= 400 || attempt.error)) return "Upstream request failed";
  return "Gateway request failed";
}

function AccessPage({ gatewayKey, onNewKey, notify }: { gatewayKey: string; onNewKey: (key: string) => void; notify: (message: string, tone?: "success" | "danger") => void }) {
  const ask = useConfirm();
  const [settings, setSettings] = useState<Settings | null>(null);
  const [error, setError] = useState("");
  const [rotating, setRotating] = useState(false);
  const [attempt, setAttempt] = useState(0);
  // Both loads are one-shot and both write state. Navigating away mid-flight, or
  // pressing Try again twice, otherwise resolves into an unmounted component or
  // lets the older reply win.
  useEffect(() => {
    let ignore = false;
    void api<Settings>("/api/admin/settings")
      .then((value) => { if (ignore) return; setSettings(value); setError(""); })
      .catch((caught) => { if (!ignore) setError(errorMessage(caught)); });
    return () => { ignore = true; };
  }, [gatewayKey, attempt]);
  const rotateKey = () => {
    if (rotating) return;
    void (async () => {
      const confirmed = await ask({
        title: "Rotate the gateway key now?",
        body: "The current key stops working immediately, and every client using it starts failing until you paste the new one. The new key is shown only once — if you close that panel without saving it, it cannot be recovered.",
        confirmLabel: "Rotate gateway key"
      });
      if (!confirmed) return;
      setRotating(true);
      try {
        const result = await api<{ gateway_key: string }>("/api/admin/access/rotate", { method: "POST" });
        onNewKey(result.gateway_key);
        notify("Gateway key rotated. Save the new key before closing the panel.");
      } catch (caught) {
        notify(errorMessage(caught), "danger");
      } finally {
        setRotating(false);
      }
    })();
  };
  const rootURL = (settings?.base_url || location.origin).replace(/\/$/, "");
  const openAIURL = `${rootURL}/v1`;
  return (
    <>
      <PageHeader eyebrow="Unified authentication" title="Connect" description="One active key works with OpenAI and Anthropic SDKs. Upstream provider secrets never leave Rotakey." />
      {error && (
        <InlineNotice tone="danger">
          {error} The examples below use this page's own address until the settings load.{" "}
          <button className="link-button" onClick={() => setAttempt((n) => n + 1)}>Try again</button>
        </InlineNotice>
      )}
      <section className="access-key-panel">
        <div className="key-prefix"><ShieldCheck size={20} aria-hidden="true" /><span><small>Current key prefix</small><code>{settings?.gateway_key_prefix ? `${settings.gateway_key_prefix}••••••••••••` : error ? "unavailable" : "Loading…"}</code></span></div>
        <div>
          <strong>Rotating the key</strong>
          <p>Rotation revokes the current key in the same database transaction and shows the replacement once. Update every application before you close that panel. Use the button at the bottom of this page.</p>
        </div>
      </section>
      <section className="section-block code-example">
        <div className="section-heading"><div><p className="eyebrow">OpenAI SDKs</p><h2>Chat Completions, Responses and Embeddings</h2></div><Button variant="quiet" onClick={() => void copyText(openAIURL).then(() => notify("OpenAI base URL copied.")).catch(() => notify(clipboardBlocked, "danger"))}><Clipboard size={14} aria-hidden="true" /> Copy base URL</Button></div>
        <pre>{`curl "${openAIURL}/chat/completions" \\
  -H "Authorization: Bearer $ROTAKEY_KEY" \\
  -H "Content-Type: application/json" \\
  -d '{"model":"provider/model-alias","messages":[{"role":"user","content":"Hello"}]}'`}</pre>
        <pre>{`curl "${openAIURL}/embeddings" \\
  -H "Authorization: Bearer $ROTAKEY_KEY" \\
  -H "Content-Type: application/json" \\
  -d '{"model":"provider/embedding-alias","input":"Text to embed"}'`}</pre>
      </section>
      <section className="section-block code-example">
        <div className="section-heading"><div><p className="eyebrow">Anthropic SDKs</p><h2>Messages SDK</h2></div><Button variant="quiet" onClick={() => void copyText(rootURL).then(() => notify("Anthropic base URL copied.")).catch(() => notify(clipboardBlocked, "danger"))}><Clipboard size={14} aria-hidden="true" /> Copy base URL</Button></div>
        <pre>{`export ANTHROPIC_BASE_URL="${rootURL}"
export ANTHROPIC_API_KEY="$ROTAKEY_KEY"

curl "${rootURL}/v1/messages" \\
  -H "x-api-key: $ROTAKEY_KEY" \\
  -H "anthropic-version: 2023-06-01" \\
  -H "content-type: application/json" \\
  -d '{"model":"provider/model-alias","max_tokens":1024,"messages":[{"role":"user","content":"Hello"}]}'`}</pre>
      </section>
      <div className="page-actions console-actionbar">
        <span>Rotating revokes the current gateway key immediately and cannot be undone.</span>
        <Button variant="danger" disabled={rotating} onClick={rotateKey}><RefreshCw size={15} aria-hidden="true" /> {rotating ? "Rotating…" : "Rotate gateway key"}</Button>
      </div>
    </>
  );
}

function SettingsPage({ notify }: { notify: (message: string, tone?: "success" | "danger") => void }) {
  const ask = useConfirm();
  const [settings, setSettings] = useState<Settings | null>(null);
  const [loadedMode, setLoadedMode] = useState<RoutingMode | null>(null);
  const [providers, setProviders] = useState<Provider[]>([]);
  const [error, setError] = useState("");
  const [attempt, setAttempt] = useState(0);
  const [busy, setBusy] = useState(false);
  useEffect(() => {
    // Try again refires this while the previous pair may still be open; the guard
    // keeps the abandoned reply from landing on top of the newer one.
    let ignore = false;
    void Promise.all([api<Settings>("/api/admin/settings"), api<{ providers: Provider[] }>("/api/admin/providers")])
      .then(([nextSettings, result]) => {
        if (ignore) return;
        // Providers only feed the two dropdown lists, so they always refresh. The
        // settings themselves are the form: once a value is on screen the operator
        // may be part-way through changing it, and a late reply must not type over
        // them. Try again only appears while the form is still empty, so it is
        // unaffected.
        setSettings((current) => current ?? nextSettings);
        setLoadedMode((current) => current ?? nextSettings.routing_mode);
        setProviders(normalizeProviders(result.providers));
        setError("");
      })
      .catch((caught) => { if (!ignore) setError(errorMessage(caught)); });
    return () => { ignore = true; };
  }, [attempt]);
  // A failed load used to leave an animating skeleton with no explanation, so the
  // page looked permanently busy rather than broken.
  if (!settings) {
    return error ? (
      <>
        <PageHeader eyebrow="Control plane policy" title="Settings" description="Bound waiting and retention so the gateway stays predictable on a small VPS." />
        <EmptyState
          level={2}
          title="Settings could not be loaded"
          description={error}
          action={<Button onClick={() => setAttempt((n) => n + 1)}><RefreshCw size={14} aria-hidden="true" /> Try again</Button>}
        />
      </>
    ) : (
      <PageSkeleton />
    );
  }
  const modeChanged = loadedMode !== null && settings.routing_mode !== loadedMode;
  const aliasesAtRisk = providers.reduce((total, provider) => total + provider.models.length, 0);
  // The number inputs carry min and max, but nothing on this page is a <form>, so
  // the browser never runs constraint validation on them: clearing the timeout field
  // made Number("") zero and posted a zero-second timeout that then became the
  // default for every new provider. Each field is checked here instead, against the
  // same bounds the inputs advertise.
  const settingsBounds: Array<[keyof Settings, string, number, number]> = [
    ["max_wait_ms", "Resource wait ceiling", 0, 30_000],
    ["default_provider_timeout_seconds", "Default request timeout", 1, 900],
    ["metadata_retention_days", "Metadata retention", 1, 3650],
    ["body_retention_days", "Captured body retention", 1, 365]
  ];
  const outOfBounds = settingsBounds.find(([key, , min, max]) => {
    const value = settings[key];
    return typeof value !== "number" || !Number.isFinite(value) || value < min || value > max;
  });
  const timeout = settings.default_provider_timeout_seconds;
  const wouldRetime = providers.filter((provider) => provider.timeout_seconds !== timeout);
  // One writer for the settings form. `applyTimeoutToAll` is the only thing that
  // reaches providers, and it is false unless the operator pressed the button that
  // says so: saving this page used to overwrite every per-provider timeout.
  const commitSettings = (applyTimeoutToAll: boolean) => {
    if (outOfBounds) {
      const [, label, min, max] = outOfBounds;
      notify(`${label} must be between ${formatNumber(min)} and ${formatNumber(max)}.`, "danger");
      return;
    }
    void (async () => {
      // Switching mode rewrites every public alias in the same transaction, which
      // changes the name live callers ask for. That deserves a question first.
      if (modeChanged) {
        const confirmed = await ask({
          title: `Switch to ${settings.routing_mode}-wise routing?`,
          body: `Up to ${aliasesAtRisk} model alias${aliasesAtRisk === 1 ? "" : "es"} will be renamed, and clients calling the old names stop working until they are updated.`,
          confirmLabel: "Switch routing mode"
        });
        if (!confirmed) return;
      }
      if (applyTimeoutToAll) {
        const confirmed = await ask({
          title: `Set every provider to ${timeout} seconds?`,
          body: `${wouldRetime.length} provider${wouldRetime.length === 1 ? "" : "s"} currently use a different timeout. Their own value is replaced and cannot be recovered.`,
          confirmLabel: "Replace every timeout",
          detail: wouldRetime.map((provider) => `${provider.name} · ${provider.timeout_seconds}s → ${timeout}s`).join("\n")
        });
        if (!confirmed) return;
      }
      setBusy(true);
      try {
        const result = await api<SettingsUpdateResult>("/api/admin/settings", {
          method: "PUT",
          json: { ...settings, apply_timeout_to_all_providers: applyTimeoutToAll }
        });
        publishRoutingMode(result.routing_mode);
        setLoadedMode(result.routing_mode);
        setProviders((current) => applyTimeoutToAll ? current.map((provider) => ({ ...provider, timeout_seconds: timeout })) : current);
        // A mode switch renames aliases in the same transaction, so the save
        // confirmation reports what changed and what could not.
        const parts = ["Settings saved."];
        if (result.providers_retimed > 0) parts.push(`${result.providers_retimed} provider${result.providers_retimed === 1 ? "" : "s"} set to ${timeout} seconds.`);
        if (result.aliases_rewritten > 0) parts.push(`${result.aliases_rewritten} model alias${result.aliases_rewritten === 1 ? "" : "es"} renamed for ${result.routing_mode === "model" ? "model" : "provider"}-wise routing.`);
        if (result.alias_conflicts.length > 0) parts.push(`Kept unchanged to avoid a collision: ${result.alias_conflicts.join(", ")}.`);
        notify(parts.join(" "), result.alias_conflicts.length > 0 ? "danger" : "success");
      } catch (caught) {
        notify(errorMessage(caught), "danger");
      } finally {
        setBusy(false);
      }
    })();
  };
  const saveSettings = () => commitSettings(false);
  // The loader deliberately refuses to type over a form the operator may be part-way
  // through, so an import has to hand the restored values in rather than ask for a
  // reload. The rail's routing-mode badge is republished from the same reply.
  const adoptImportedSettings = () => {
    void Promise.all([api<Settings>("/api/admin/settings"), api<{ providers: Provider[] }>("/api/admin/providers")])
      .then(([nextSettings, result]) => {
        setSettings(nextSettings);
        setLoadedMode(nextSettings.routing_mode);
        publishRoutingMode(nextSettings.routing_mode);
        setProviders(normalizeProviders(result.providers));
      })
      .catch(() => notify("The bundle was imported, but this page could not reload. Refresh before saving, or Save will write the old settings back over it.", "danger"));
  };
  return (
    <>
      <PageHeader eyebrow="Control plane policy" title="Settings" description="Bound waiting and retention so the gateway stays predictable on a small VPS." />
      <section className="settings-list">
        <label className="settings-row"><span><strong>Routing mode</strong><small>{settings.routing_mode === "model" ? "Model-wise: one alias pools every provider publishing that name, rotating across providers and keys. Saving strips the provider prefix from aliases that carry one." : "Provider-wise: each alias belongs to one provider. Saving prepends the provider slug to aliases that lack one."}</small></span><div><select value={settings.routing_mode} onChange={(event) => setSettings({ ...settings, routing_mode: event.target.value as RoutingMode })}><option value="provider">Provider-wise</option><option value="model">Model-wise (pooled)</option></select></div></label>
        <label className="settings-row"><span><strong>Default Anthropic resource provider</strong><small>Files have no model field, so uploads need one native Anthropic provider. Batches remain model-routed.</small></span><div><select value={settings.default_anthropic_provider_id || ""} onChange={(event) => setSettings({ ...settings, default_anthropic_provider_id: event.target.value })}><option value="">Not configured</option>{providers.filter((provider) => provider.api_format === "anthropic" && provider.enabled).map((provider) => {
          const noResourceAPIs = foundryHasNoResourceAPIs(provider);
          return <option key={provider.id} value={provider.id} disabled={noResourceAPIs}>{provider.name}{noResourceAPIs ? " — no Files or Batches" : ""}</option>;
        })}</select></div></label>
        <label className="settings-row"><span><strong>Resource wait ceiling</strong><small>Only files, batches and token counting use this cutoff. Inference waits until capacity is available or the client cancels.</small></span><div><input type="number" min={0} max={30000} step={100} value={settings.max_wait_ms} onChange={(e) => setSettings({ ...settings, max_wait_ms: Number(e.target.value) })} /><code>ms</code></div></label>
        {/* This row holds a button as well as its field, so it is a div with an
            explicit label: a wrapping label would swallow the button's clicks. */}
        <div className="settings-row settings-row--wide">
          <span><strong><label htmlFor="default-provider-timeout">Default request timeout</label></strong><small>How long the gateway waits for a provider to answer. A new provider starts with this value. Providers you already added keep their own timeout unless you replace it here.</small></span>
          <div>
            <input id="default-provider-timeout" type="number" min={1} max={900} value={settings.default_provider_timeout_seconds} onChange={(e) => setSettings({ ...settings, default_provider_timeout_seconds: Number(e.target.value) })} />
            <code>seconds</code>
            <Button variant="quiet" disabled={busy || wouldRetime.length === 0} onClick={() => commitSettings(true)}>{wouldRetime.length === 0 ? "All providers match" : `Replace on ${wouldRetime.length} provider${wouldRetime.length === 1 ? "" : "s"}`}</Button>
          </div>
        </div>
        <label className="settings-row"><span><strong>Save all request data</strong><small>Capture input and output for every model, including streamed replies and errors. Bodies are encrypted on this VPS.</small></span><div><input type="checkbox" role="switch" checked={Boolean(settings.capture_all_requests)} onChange={(e) => setSettings({ ...settings, capture_all_requests: e.target.checked })} /><code>{settings.capture_all_requests ? "On" : "Off"}</code></div></label>
        <label className="settings-row"><span><strong>Metadata retention</strong><small>Request IDs, routing attempts, status, latency and usage. Drive backup settings control cleanup when Drive is connected.</small></span><div><input type="number" min={1} max={3650} value={settings.metadata_retention_days} onChange={(e) => setSettings({ ...settings, metadata_retention_days: Number(e.target.value) })} /><code>days</code></div></label>
        <label className="settings-row"><span><strong>Captured body retention</strong><small>Only applies to model routes where encrypted body capture is enabled.</small></span><div><input type="number" min={1} max={365} value={settings.body_retention_days} onChange={(e) => setSettings({ ...settings, body_retention_days: Number(e.target.value) })} /><code>days</code></div></label>
      </section>
      <div className="page-actions console-actionbar">
        <span>{modeChanged ? "Saving a new routing mode renames existing model aliases." : "Changes apply to new requests without restarting the gateway."}</span>
        <Button disabled={busy} onClick={saveSettings}>{busy ? "Saving…" : "Save settings"}</Button>
      </div>
      <DriveBackup notify={notify} />
      <RepairAgentSettings providers={providers} />
      <ConfigTransfer notify={notify} onImported={adoptImportedSettings} />
      <section className="security-baseline">
        <ShieldCheck size={19} aria-hidden="true" />
        <div><strong>Protections that are always on</strong><p>Provider API keys are stored encrypted, admin sessions use HttpOnly cookies with CSRF checks, and the gateway refuses to call private network addresses.</p></div>
      </section>
    </>
  );
}

// ConfigTransfer writes the whole provider, model, key and limit setup to one file
// and replays it. Keys are left out unless they are asked for: the bundle stores
// them in plain text with nothing protecting the file, and the default action of a
// button should not be the one that writes every provider secret to disk.
function ConfigTransfer({ notify, onImported }: { notify: (message: string, tone?: "success" | "danger") => void; onImported: () => void }) {
  const ask = useConfirm();
  const [busy, setBusy] = useState<"export" | "import" | null>(null);
  const [includeSecrets, setIncludeSecrets] = useState(false);
  const [result, setResult] = useState<ImportResult | null>(null);

  const exportConfig = async () => {
    // The warning used to be a toast fired after the file had already been written,
    // which is not a warning — it is a notification that it is too late.
    if (includeSecrets) {
      const confirmed = await ask({
        title: "Write every provider API key to a file?",
        body: "The file holds your provider keys in plain text and nothing protects it. Save it somewhere private, keep it out of synced or shared folders, and delete it once the restore is done.",
        confirmLabel: "Download with keys"
      });
      if (!confirmed) return;
    }
    setBusy("export");
    try {
      // Export is a POST so the CSRF check applies; a bundle with plaintext keys
      // must not be reachable by a cross-site GET on the session cookie.
      const bundle = await api<Record<string, unknown>>(`/api/admin/config/export?secrets=${includeSecrets}`, { method: "POST" });
      const stamp = new Date().toISOString().replace(/[-:T]/g, "").slice(0, 15);
      const url = URL.createObjectURL(new Blob([JSON.stringify(bundle, null, 2)], { type: "application/json" }));
      const anchor = document.createElement("a");
      anchor.href = url;
      anchor.download = `rotakey-config-${stamp}.json`;
      document.body.appendChild(anchor);
      anchor.click();
      anchor.remove();
      URL.revokeObjectURL(url);
      notify(includeSecrets ? "Configuration exported with API keys in plain text. Store the file like a password." : "Configuration exported without API keys.");
    } catch (caught) {
      notify(errorMessage(caught), "danger");
    } finally {
      setBusy(null);
    }
  };

  const importConfig = async (file: File) => {
    setBusy("import");
    setResult(null);
    try {
      const bundle = JSON.parse(await file.text());
      const imported = await api<ImportResult>("/api/admin/config/import", { method: "POST", json: bundle });
      setResult(imported);
      const created = imported.providers_created + imported.models_created + imported.credentials_created;
      // The bundle also rewrites the six settings in the form above. Without this the
      // form still held the values loaded before the import, and the Save button a
      // few pixels below wrote them straight back over what was just restored.
      onImported();
      notify(`Setup restored: ${imported.providers_created + imported.providers_updated} provider${imported.providers_created + imported.providers_updated === 1 ? "" : "s"}, ${imported.models_created + imported.models_updated} model route${imported.models_created + imported.models_updated === 1 ? "" : "s"}, ${imported.credentials_created + imported.credentials_updated} API key${imported.credentials_created + imported.credentials_updated === 1 ? "" : "s"}${created === 0 ? " (all already present)" : ""}.`, imported.warnings.length > 0 ? "danger" : "success");
    } catch (caught) {
      notify(caught instanceof SyntaxError ? "That file is not valid JSON." : errorMessage(caught), "danger");
    } finally {
      setBusy(null);
    }
  };

  // The file picker used to start the import the moment a file was chosen, so a
  // misclick could overwrite a working setup with no way back. The bundle is read
  // first, and the operator confirms against what it actually contains.
  const reviewThenImport = async (file: File) => {
    let summary = "";
    try {
      const bundle = JSON.parse(await file.text()) as {
        providers?: unknown[];
        models?: unknown[];
        credentials?: unknown[];
        routing_mode?: string;
      };
      const counts = [
        `${bundle.providers?.length ?? 0} provider${bundle.providers?.length === 1 ? "" : "s"}`,
        `${bundle.models?.length ?? 0} model route${bundle.models?.length === 1 ? "" : "s"}`,
        `${bundle.credentials?.length ?? 0} API key${bundle.credentials?.length === 1 ? "" : "s"}`
      ];
      summary = `${counts.join("\n")}${bundle.routing_mode ? `\nSets ${bundle.routing_mode}-wise routing` : ""}`;
    } catch {
      notify("That file is not valid JSON.", "danger");
      return;
    }
    const confirmed = await ask({
      title: `Import ${file.name}?`,
      body: "The bundle is replayed in one transaction: matching providers, model routes and API keys are overwritten with the values in the file, and the settings on this page are replaced by the ones it carries. Existing items not in the file are left alone.",
      confirmLabel: "Import configuration",
      detail: summary
    });
    if (!confirmed) return;
    await importConfig(file);
  };

  return (
    <section className="settings-list config-transfer">
      {/* These rows hold buttons rather than a single control, so they are plain
          divs: a wrapping label would steal clicks and nest interactive labels. */}
      <div className="settings-row">
        <span><strong>Export configuration</strong><small>Writes every provider, model route and rate limit to one JSON file, sorted A-to-Z. Import it on another install to reproduce this setup. API keys are left out unless you ask for them, because the file stores them in plain text.</small></span>
        <div>
          <label className="config-transfer__secrets"><input type="checkbox" checked={includeSecrets} onChange={(event) => setIncludeSecrets(event.target.checked)} /><span>Include API keys</span></label>
          <Button variant="quiet" disabled={busy !== null} onClick={() => void exportConfig()}><Download size={14} aria-hidden="true" /> {busy === "export" ? "Exporting…" : "Export"}</Button>
        </div>
      </div>
      <div className="settings-row">
        <span><strong>Import configuration</strong><small>Replays a bundle in one transaction. Providers match on identifier and models on alias, so re-importing updates instead of duplicating. You see what the file contains before anything is written.</small></span>
        <div>
          <input id="config-import-file" type="file" accept="application/json,.json" style={{ display: "none" }} onChange={(event) => { const file = event.target.files?.[0]; event.target.value = ""; if (file) void reviewThenImport(file); }} />
          <Button variant="quiet" disabled={busy !== null} onClick={() => document.getElementById("config-import-file")?.click()}><Upload size={14} aria-hidden="true" /> {busy === "import" ? "Importing…" : "Import"}</Button>
        </div>
      </div>
      {result && (
        <div className="config-transfer__result">
          <strong>Import summary</strong>
          <ul>
            <li>Routing mode set to {result.routing_mode === "model" ? "model-wise (pooled)" : "provider-wise"}</li>
            <li>Providers: {result.providers_created} created · {result.providers_updated} updated</li>
            <li>Model routes: {result.models_created} created · {result.models_updated} updated</li>
            <li>API keys: {result.credentials_created} created · {result.credentials_updated} updated{result.credentials_skipped > 0 ? ` · ${result.credentials_skipped} skipped` : ""}</li>
          </ul>
          {result.credentials_unverified > 0 && <InlineNotice tone="danger">{result.credentials_unverified} imported API key{result.credentials_unverified === 1 ? " was" : "s were"} saved without contacting the provider. Use Test on each provider to confirm they work.</InlineNotice>}
          {/* Two providers can raise the same warning text, and using the text as
              the key made React drop the duplicate. The index is stable here: the
              list is rendered whole from one import result and never reordered. */}
          {result.warnings.map((warning, index) => <InlineNotice key={index} tone="danger">{warning}</InlineNotice>)}
        </div>
      )}
    </section>
  );
}

type CredentialDraft = {
  id: string;
  label: string;
  secret: string;
  is_primary: boolean;
};

function uniqueKeyLines(value: string) {
  const seen = new Set<string>();
  const keys: string[] = [];
  for (const line of value.split(/\r?\n/)) {
    const key = line.trim();
    if (!key || seen.has(key)) continue;
    seen.add(key);
    keys.push(key);
  }
  return keys;
}

function automaticCredentialEntries(provider: Provider, secrets: string[], preferred = new Map<string, string>()) {
  const used = new Set(provider.credentials.map((credential) => credential.label.toLocaleLowerCase()));
  let sequence = provider.credentials.length + 1;
  return secrets.map((secret) => {
    let label = preferred.get(secret) ?? "";
    if (!label || used.has(label.toLocaleLowerCase())) {
      do {
        label = `Key ${sequence}`;
        sequence += 1;
      } while (used.has(label.toLocaleLowerCase()));
    }
    used.add(label.toLocaleLowerCase());
    return { label, secret };
  });
}

let credentialDraftSequence = 0;

function newCredentialDraft(): CredentialDraft {
  credentialDraftSequence += 1;
  return {
    id: `credential-draft-${Date.now()}-${credentialDraftSequence}`,
    label: "",
    secret: "",
    is_primary: false,
  };
}

function CredentialEntries({ value, onChange }: { value: CredentialDraft[]; onChange: (value: CredentialDraft[]) => void }) {
  const update = (id: string, patch: Partial<CredentialDraft>) => {
    onChange(value.map((credential) => {
      if (patch.is_primary) {
        return credential.id === id ? { ...credential, ...patch } : { ...credential, is_primary: false };
      }
      return credential.id === id ? { ...credential, ...patch } : credential;
    }));
  };
  return (
    <div className="credential-entry-list">
      <div className="credential-entry-list__intro">
        <div><strong>API keys</strong><small>Add each key separately. Choosing a primary is optional.</small></div>
        <Button type="button" variant="quiet" disabled={value.length >= 100} onClick={() => onChange([...value, newCredentialDraft()])}><Plus size={14} aria-hidden="true" /> Add another API key</Button>
      </div>
      {value.map((credential, index) => (
        // Every entry repeats the same three field labels, so the group is named
        // and each field carries its number: "Label" three times over tells a
        // screen reader operator nothing about which key they are filling in.
        <section className="credential-entry" key={credential.id} aria-label={`API key ${index + 1}${credential.label.trim() ? `, ${credential.label.trim()}` : ""}`}>
          <header>
            <strong>API key {index + 1}</strong>
            {value.length > 1 && <Button type="button" variant="quiet" onClick={() => onChange(value.filter((item) => item.id !== credential.id))} aria-label={`Remove API key ${index + 1}${credential.label.trim() ? `, ${credential.label.trim()}` : ""}`}><Trash2 size={13} aria-hidden="true" /> Remove</Button>}
          </header>
          <div className="field-pair">
            <label className="field"><span>Label</span><input placeholder="Production key" value={credential.label} onChange={(event) => update(credential.id, { label: event.target.value })} aria-label={`Label for API key ${index + 1}`} /></label>
            {/* autoComplete="off" is widely ignored for password fields; the
                new-password token is what actually stops a manager offering the
                operator's own saved credentials for a provider's API key. */}
            <label className="field"><span>API key</span><input type="password" autoComplete="new-password" spellCheck={false} placeholder="Paste provider API key" value={credential.secret} onChange={(event) => update(credential.id, { secret: event.target.value })} aria-label={`Secret for API key ${index + 1}`} /></label>
          </div>
          <label className="primary-choice">
            <input type="checkbox" checked={credential.is_primary} onChange={(event) => update(credential.id, { is_primary: event.target.checked })} aria-label={`Try API key ${index + 1} first while it has capacity`} />
            <span><strong>Primary</strong><small>Try this key first while it has capacity.</small></span>
          </label>
        </section>
      ))}
    </div>
  );
}

function credentialInputs(value: CredentialDraft[], limits: RatePolicy, unverifiedLabels: string[] = []) {
  const unverified = new Set(unverifiedLabels);
  return value
    .filter((credential) => credential.label.trim() && credential.secret.trim())
    .map((credential) => ({
      label: credential.label.trim(),
      secret: credential.secret.trim(),
      is_primary: credential.is_primary,
      enabled: true,
      allow_unverified: unverified.has(credential.label.trim()),
      limits,
    }));
}

function routeInputsFromSelection(selected: Record<string, string>, catalogIDs = new Set<string>(), catalog: DiscoveredModel[] = []): RouteDraft[] {
  const catalogByID = new Map(catalog.map((model) => [model.id, model]));
  return Object.entries(selected).map(([upstreamModel, publicAlias]) => {
    const embeddings = /(^|[-_/.])embed(?:ding|dings)?($|[-_/.0-9])|embedding/i.test(upstreamModel);
    return ({
    public_alias: publicAlias.trim(),
    upstream_model: upstreamModel,
    manual: !catalogIDs.has(upstreamModel),
    supports_chat: !embeddings,
    supports_responses: false,
    supports_messages: !embeddings,
    supports_embeddings: embeddings,
    default_max_output_tokens: 1024,
    context_window: catalogByID.get(upstreamModel)?.context_window,
    capabilities: catalogByID.get(upstreamModel)?.capabilities,
    type: catalogByID.get(upstreamModel)?.type,
	metadata: catalogByID.get(upstreamModel)?.metadata,
    input_cost_per_million_usd: 0,
    output_cost_per_million_usd: 0,
    request_cost_usd: undefined,
    tokenizer: "heuristic",
    capture_bodies: false,
    strip_parameters: [],
    enabled: true,
  });
  });
}

export default App;
