// The appearance is a per-machine preference, so it lives in localStorage
// rather than in the service settings.
export type Theme = "system" | "light" | "dark";

export const isMac = navigator.userAgent.includes("Mac");

export function readStorage(key: string): string {
  try {
    return localStorage.getItem(key) ?? "";
  } catch {
    return "";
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

const darkQuery = window.matchMedia("(prefers-color-scheme: dark)");
let currentTheme: Theme = "system";

function syncResolvedTheme() {
  const dark = currentTheme === "dark" || (currentTheme === "system" && darkQuery.matches);
  document.documentElement.dataset.resolvedTheme = dark ? "dark" : "light";
}
darkQuery.addEventListener("change", syncResolvedTheme);

/** applyTheme shows a theme without storing it. */
export function applyTheme(theme: Theme) {
  currentTheme = theme;
  if (theme === "system") delete document.documentElement.dataset.theme;
  else document.documentElement.dataset.theme = theme;
  syncResolvedTheme();
}
