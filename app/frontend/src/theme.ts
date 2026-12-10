// The appearance is a per-machine preference, so it lives in localStorage
// rather than in the service settings.
export type Theme = "system" | "light" | "dark";
export type Density = "comfortable" | "compact";

export function readStorage(key: string, fallback = ""): string {
  try {
    return localStorage.getItem(key) ?? fallback;
  } catch {
    return fallback;
  }
}

export function writeStorage(key: string, value: string) {
  try {
    localStorage.setItem(key, value);
  } catch {
    // unavailable storage: the choice lasts until the window reloads
  }
}

export function loadTheme(): Theme {
  const v = readStorage("theme");
  return v === "light" || v === "dark" ? v : "system";
}

export function saveTheme(theme: Theme) {
  writeStorage("theme", theme);
}

let currentTheme: Theme = "system";
let darkQuery: MediaQueryList | null = null;

function syncResolvedTheme() {
  const dark = currentTheme === "dark" || (currentTheme === "system" && !!darkQuery?.matches);
  document.documentElement.dataset.resolvedTheme = dark ? "dark" : "light";
}

export function applyTheme(theme: Theme) {
  currentTheme = theme;
  if (theme === "system") delete document.documentElement.dataset.theme;
  else document.documentElement.dataset.theme = theme;
  if (!darkQuery && typeof window !== "undefined" && typeof window.matchMedia === "function") {
    darkQuery = window.matchMedia("(prefers-color-scheme: dark)");
    darkQuery.addEventListener("change", syncResolvedTheme);
  }
  syncResolvedTheme();
}

export function loadDensity(): Density {
  return readStorage("density") === "compact" ? "compact" : "comfortable";
}

export function saveDensity(density: Density) {
  writeStorage("density", density);
}

export function applyDensity(density: Density) {
  if (density === "compact") document.documentElement.dataset.density = "compact";
  else delete document.documentElement.dataset.density;
}
