import { get, setText, t } from "./dom.js";
import {
  captureResultKey, captureSettingsKey, normalizeExcludedSite, normalizeExcludedType, parseCaptureExclusions,
  readCaptureSettings,
} from "./capture-settings.js";

const form = get("capture-settings");
const enabled = get("capture-enabled");
const sites = get("capture-sites");
const types = get("capture-types");
const save = get("capture-save");
const settingsResult = get("capture-settings-result");

for (const [id, key] of [
  ["capture-enabled-label", "captureEnabled"],
  ["capture-help", "captureHelp"],
  ["capture-exclusions", "captureExclusions"],
  ["capture-sites-label", "captureSites"],
  ["capture-sites-help", "captureSitesHelp"],
  ["capture-types-label", "captureTypes"],
  ["capture-types-help", "captureTypesHelp"],
  ["capture-save", "captureSave"],
]) get(id).textContent = t(key);

function render(settings) {
  enabled.checked = settings.enabled;
  sites.value = settings.sites.join("\n");
  types.value = settings.types.join(", ");
  // The count tells that some downloads stay with the browser.
  const count = settings.sites.length + settings.types.length;
  get("capture-exclusions").textContent = t("captureExclusions") + (count > 0 ? ` (${count})` : "");
}

async function store(changes) {
  setText(settingsResult, "");
  try {
    const settings = { ...await readCaptureSettings(), ...changes };
    await chrome.storage.local.set({ [captureSettingsKey]: settings });
    return settings;
  } catch {
    setText(settingsResult, t("captureSettingsFailed"));
    return null;
  }
}

for (const input of [sites, types]) {
  input.addEventListener("input", () => input.setCustomValidity(""));
}

// The switch takes effect at once; exclusions are saved with the button.
enabled.addEventListener("change", async () => {
  if (!await store({ enabled: enabled.checked })) enabled.checked = !enabled.checked;
});

form.addEventListener("submit", async (event) => {
  event.preventDefault();
  const websiteExclusions = parseCaptureExclusions(sites.value, normalizeExcludedSite);
  const typeExclusions = parseCaptureExclusions(types.value, normalizeExcludedType);
  sites.setCustomValidity(websiteExclusions ? "" : t("captureInvalidSites"));
  types.setCustomValidity(typeExclusions ? "" : t("captureInvalidTypes"));
  if (!form.reportValidity()) return;
  save.disabled = true;
  const saved = await store({ sites: websiteExclusions, types: typeExclusions });
  if (saved) {
    render(saved);
    setText(settingsResult, t("captureSettingsSaved"));
  }
  save.disabled = false;
});

function renderResult(message) {
  setText(get("capture-result"), message ? t(message) : "");
}

chrome.storage.onChanged.addListener((changes, area) => {
  if (area === "local" && changes[captureResultKey]) renderResult(changes[captureResultKey].newValue);
});
void chrome.storage.local.get(captureResultKey).then((stored) => renderResult(stored[captureResultKey]), () => {});
void readCaptureSettings().then((settings) => {
  render(settings);
  save.disabled = false;
}, () => setText(settingsResult, t("captureSettingsUnreadable")));
