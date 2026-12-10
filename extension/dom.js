export const get = (id) => document.getElementById(id);
export const t = (key, substitutions) => chrome.i18n.getMessage(key, substitutions);

export function setText(element, value) {
  if (element.textContent !== value) element.textContent = value;
}

export function setDocumentLang() {
  document.documentElement.lang = t("@@ui_locale").replaceAll("_", "-");
}
