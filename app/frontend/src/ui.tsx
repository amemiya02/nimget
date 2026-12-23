import { Fragment, useCallback, useEffect, useId, useLayoutEffect, useRef, useState, type InputHTMLAttributes, type ReactNode } from "react";
import { Clipboard } from "@wailsio/runtime";
import { Check, X, type LucideIcon } from "lucide-react";
import { eta } from "./format";
import { useI18n } from "./i18n";

/** focusSearch focuses the search field, which is always there. */
export function focusSearch() {
  document.querySelector<HTMLInputElement>(".search input")?.focus({ preventScroll: true });
}

/** refocus gives the focus of an element that went away to the current row, or else to the search. It
 * waits for the end of the render, which can choose another current row or focus something itself. */
function refocus() {
  queueMicrotask(() => {
    if (document.activeElement !== document.body) return;
    const row = document.querySelector<HTMLElement>(".row[aria-current]");
    if (row) row.focus();
    else focusSearch();
  });
}

/** useFocusFallback calls refocus when the element it is attached to goes away with the focus. */
export function useFocusFallback<T extends HTMLElement>() {
  const element = useRef<T | null>(null);
  const ref = useCallback((node: T | null) => {
    if (!node && element.current?.contains(document.activeElement)) refocus();
    element.current = node;
  }, []);
  return { element, ref };
}

/** useWindowKeys handles keys pressed outside text fields, menus and dialogs. */
export function useWindowKeys(handler: (event: KeyboardEvent, target: HTMLElement | null) => void) {
  const latest = useRef(handler);
  latest.current = handler;
  useEffect(() => {
    const listener = (event: KeyboardEvent) => {
      if (event.defaultPrevented || event.isComposing || document.querySelector("dialog[open], [role=menu]")) return;
      const target = event.target instanceof HTMLElement ? event.target : null;
      if (target?.matches("textarea, select, input:not([type=checkbox], [type=radio])")) return;
      latest.current(event, target);
    };
    window.addEventListener("keydown", listener);
    return () => window.removeEventListener("keydown", listener);
  }, []);
}

/** Modal is a native dialog that closes on Escape and on a backdrop click. */
export function Modal({ title, size = "", onClose, children, footer }: {
  title: ReactNode;
  size?: "" | "small" | "wide";
  onClose: () => void;
  children: ReactNode;
  footer?: ReactNode;
}) {
  const { t } = useI18n();
  const titleId = useId();
  const ref = useRef<HTMLDialogElement>(null);
  useLayoutEffect(() => {
    const dialog = ref.current!;
    const trigger = document.activeElement;
    // React's autoFocus prop focuses on mount, before a native dialog is open.
    dialog.querySelector("[data-initial-focus]")?.setAttribute("autofocus", "");
    dialog.setAttribute("closedby", "any");
    dialog.showModal();
    return () => {
      dialog.close();
      const active = document.activeElement;
      if (trigger && !trigger.isConnected && (active === document.body || dialog.contains(active))) refocus();
    };
  }, []);
  return (
    <dialog
      ref={ref}
      className={`modal ${size}`}
      aria-labelledby={titleId}
      onCancel={(event) => {
        event.preventDefault();
        onClose();
      }}
      onMouseDown={(event) => {
        if ("closedBy" in HTMLDialogElement.prototype || event.target !== event.currentTarget) return;
        const { left, right, top, bottom } = event.currentTarget.getBoundingClientRect();
        if (event.clientX < left || event.clientX > right || event.clientY < top || event.clientY > bottom) {
          event.preventDefault();
          onClose();
        }
      }}
    >
      <header className="modal-head">
        <h2 id={titleId}>{title}</h2>
        <button type="button" className="icon ghost" onClick={onClose} aria-label={t("common.close")} title={t("common.close")}>
          <X size={16} />
        </button>
      </header>
      <div className="modal-body">{children}</div>
      {footer && <footer className="modal-foot">{footer}</footer>}
    </dialog>
  );
}

export function ConfirmModal({ title, body, confirmLabel, onCancel, onConfirm }: {
  title: string;
  body: string;
  confirmLabel: string;
  onCancel: () => void;
  onConfirm: () => void;
}) {
  const { t } = useI18n();
  return (
    <Modal
      size="small"
      title={title}
      onClose={onCancel}
      footer={
        <>
          <button type="button" data-initial-focus onClick={onCancel}>{t("common.cancel")}</button>
          <button type="button" className="primary" onClick={onConfirm}>{confirmLabel}</button>
        </>
      }
    >
      <p>{body}</p>
    </Modal>
  );
}

export type MenuEntry = {
  icon: LucideIcon;
  label: string;
  onSelect: () => void;
  danger?: boolean;
  /** checked makes the entry one of the choices of a MenuGroup. */
  checked?: boolean;
};
export type MenuGroup = { title: string; choices: MenuEntry[] };
/** MenuAnchor is the control that opened a menu, and the pointer position for a context menu. */
export type MenuAnchor = { trigger: HTMLElement; x?: number; y?: number };

/** Menu lists actions below its trigger, or at the pointer. */
export function Menu({ id, label, anchor, entries, onClose }: {
  id?: string;
  label: string;
  anchor: MenuAnchor;
  entries: (MenuEntry | MenuGroup)[];
  onClose: () => void;
}) {
  const { trigger } = anchor;
  const { element: menu, ref } = useFocusFallback<HTMLDivElement>();
  const [position, setPosition] = useState({ left: 0, top: 0 });
  useLayoutEffect(() => {
    const { offsetWidth: width, offsetHeight: height } = menu.current!;
    const box = trigger.getBoundingClientRect();
    const below = box.bottom + 4;
    const top = anchor.y ?? (below + height + 8 > window.innerHeight ? box.top - height - 4 : below);
    const left = anchor.x ?? box.right - width;
    setPosition({
      left: Math.max(8, Math.min(left, window.innerWidth - width - 8)),
      top: Math.max(8, Math.min(top, window.innerHeight - height - 8)),
    });
    menu.current!.querySelector("button")?.focus({ preventScroll: true });
  }, [anchor, menu, trigger]);
  useLayoutEffect(() => {
    // A download update can remove the focused action without moving focus.
    if (document.activeElement === document.body) menu.current?.querySelector("button")?.focus({ preventScroll: true });
  });
  useEffect(() => {
    const close = (event: MouseEvent) => {
      const target = event.target as Node;
      // The trigger button closes its own menu when it is clicked again.
      if (menu.current?.contains(target) || (trigger instanceof HTMLButtonElement && trigger.contains(target))) return;
      onClose();
    };
    window.addEventListener("mousedown", close);
    window.addEventListener("blur", onClose);
    return () => {
      window.removeEventListener("mousedown", close);
      window.removeEventListener("blur", onClose);
    };
  }, [menu, onClose, trigger]);
  const dismiss = () => {
    trigger.focus({ preventScroll: true });
    onClose();
  };
  const button = (entry: MenuEntry) => (
    <button
      key={entry.label}
      role={entry.checked === undefined ? "menuitem" : "menuitemradio"}
      aria-checked={entry.checked}
      tabIndex={-1}
      className={entry.danger ? "destructive" : ""}
      onClick={() => {
        dismiss();
        entry.onSelect();
      }}
    >
      <entry.icon size={16} aria-hidden="true" />
      <span className="grow">{entry.label}</span>
      {entry.checked && <Check size={16} aria-hidden="true" />}
    </button>
  );
  return (
    <div
      id={id}
      ref={ref}
      className="menu"
      style={position}
      role="menu"
      aria-label={label}
      onBlur={(event) => {
        if (event.relatedTarget && event.relatedTarget !== trigger && !event.currentTarget.contains(event.relatedTarget)) onClose();
      }}
      onKeyDown={(event) => {
        if (event.key === "Escape" || event.key === "Tab") {
          if (event.key === "Escape") event.preventDefault();
          dismiss(); // Tab then moves on from the trigger
          return;
        }
        const buttons = [...event.currentTarget.querySelectorAll("button")];
        const index = buttons.indexOf(document.activeElement as HTMLButtonElement);
        const last = buttons.length - 1;
        let next: number | undefined = {
          Home: 0,
          End: last,
          ArrowUp: index <= 0 ? last : index - 1,
          ArrowDown: index === last ? 0 : index + 1,
        }[event.key];
        if (next === undefined && event.key.length === 1 && event.key !== " " && !event.metaKey && !event.ctrlKey && !event.altKey) {
          // Type-ahead: the next entry that starts with the typed character.
          const typed = event.key.toLowerCase();
          const order = buttons.map((_, i) => (index + 1 + i) % buttons.length);
          next = order.find((i) => buttons[i].textContent?.trim().toLowerCase().startsWith(typed));
        }
        if (next === undefined) return;
        event.preventDefault();
        buttons[next]?.focus();
      }}
    >
      {entries.map((entry, i) => "choices" in entry ? (
        <div key={entry.title} role="group" aria-label={entry.title}>
          <div className="menu-sep" role="separator" />
          <div className="menu-title" aria-hidden="true">{entry.title}</div>
          {entry.choices.map(button)}
        </div>
      ) : (
        <Fragment key={entry.label}>
          {entry.danger && i > 0 && <div className="menu-sep" role="separator" />}
          {button(entry)}
        </Fragment>
      ))}
    </div>
  );
}

let ownCopy = "";
/** takeOwnCopy reports, once, text that a CopyButton put on the clipboard. NimGet must not offer to download it. */
export function takeOwnCopy(text: string): boolean {
  const own = text === ownCopy;
  if (own) ownCopy = "";
  return own;
}

export function CopyButton({ text, label }: { text: string; label: string }) {
  const { t } = useI18n();
  const [copied, setCopied] = useState(false);
  useEffect(() => {
    if (!copied) return;
    const timer = window.setTimeout(() => setCopied(false), 2000);
    return () => window.clearTimeout(timer);
  }, [copied]);
  return (
    <button
      type="button"
      className="small copy"
      aria-label={copied ? t("common.copied") : label}
      onClick={() => {
        ownCopy = text;
        // The Wails clipboard also works in WKWebView, where the page is not a secure context.
        Clipboard.SetText(text).then(() => setCopied(true)).catch(() => {});
      }}
    >
      {t(copied ? "common.copied" : "common.copy")}
    </button>
  );
}

/** RetryCountdown says when a download that lost its connection starts again. After that time it can
 * still wait for a free slot or for the queue window; then it shows children. */
export function RetryCountdown({ at, children }: { at: string; children?: ReactNode }) {
  const { t } = useI18n();
  const [now, setNow] = useState(() => Date.now());
  useEffect(() => {
    const timer = window.setInterval(() => setNow(Date.now()), 1000);
    return () => window.clearInterval(timer);
  }, []);
  const left = Math.ceil((Date.parse(at) - now) / 1000);
  return left > 0 ? <span>{t("row.retryIn", { t: eta(left, 1, t) })}</span> : <>{children}</>;
}

export function InputField({ id, label, hint, error, describedBy, ...input }: InputHTMLAttributes<HTMLInputElement> & {
  id: string;
  label: string;
  hint?: string;
  error?: string;
  describedBy?: string;
}) {
  const description = [hint && `${id}-hint`, error && `${id}-error`, describedBy].filter(Boolean).join(" ");
  return (
    <div className="field">
      <label className="field-label" htmlFor={id}>{label}</label>
      <input {...input} id={id} aria-invalid={input["aria-invalid"] ?? !!error} aria-describedby={description || undefined} />
      {hint && <span className="hint" id={`${id}-hint`}>{hint}</span>}
      {error && <span className="form-error" id={`${id}-error`}>{error}</span>}
    </div>
  );
}

export function Switch({ checked, onChange, label, hint }: { checked: boolean; onChange: (v: boolean) => void; label: ReactNode; hint?: ReactNode }) {
  return (
    <label className="set-row">
      <span className="set-text">
        <span className="set-label">{label}</span>
        {hint && <span className="hint">{hint}</span>}
      </span>
      <input type="checkbox" className="switch" checked={checked} onChange={(e) => onChange(e.target.checked)} />
    </label>
  );
}

/** Segmented is a row of native radio buttons, so arrow keys work. */
export function Segmented<V extends string | number>({ label, value, options, onChange }: { label: string; value: V; options: { value: V; label: string }[]; onChange: (v: V) => void }) {
  const name = useId();
  return (
    <div className="segmented" role="radiogroup" aria-label={label}>
      {options.map((o) => (
        <label key={o.value}>
          <input type="radio" name={name} checked={o.value === value} onChange={() => onChange(o.value)} />
          {o.label}
        </label>
      ))}
    </div>
  );
}

/** Field is a labelled form control with an optional hint. A plain field
 * holds buttons, which a <label> would activate on any click. */
export function Field({ label, hint, children, plain }: { label: ReactNode; hint?: ReactNode; children: ReactNode; plain?: boolean }) {
  const Tag = plain ? "div" : "label";
  return (
    <Tag className="field">
      <span className="field-label">{label}</span>
      {children}
      {hint && <span className="hint">{hint}</span>}
    </Tag>
  );
}
