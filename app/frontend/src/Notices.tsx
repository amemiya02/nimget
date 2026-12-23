import { useCallback, useEffect, useRef, useState } from "react";
import { CircleAlert, CircleCheck, Clipboard, X } from "lucide-react";
import { message } from "./api";
import { useI18n } from "./i18n";
import { useFocusFallback } from "./ui";

/** An error and a clipboard offer stay until they are dismissed; a keyboard needs time to reach them. An "ok" leaves by itself. */
export type Notice = {
  id: number;
  kind: "ok" | "error" | "offer";
  text: string;
  detail?: string;
  action?: { label: string; opensDialog?: boolean; run: () => void };
};
/** Notify shows a notice and returns its id. */
export type Notify = (notice: Omit<Notice, "id">) => number;

const visibleMs = 4000;
const maxMessages = 3; // one clipboard offer can stand beside them
const icons = { ok: CircleCheck, error: CircleAlert, offer: Clipboard };
let lastID = 0;

export function useNotices() {
  const [notices, setNotices] = useState<Notice[]>([]);
  const dismiss = useCallback((id: number) => setNotices((list) => list.filter((notice) => notice.id !== id)), []);
  const notify: Notify = useCallback((notice) => {
    const id = ++lastID;
    setNotices((list) => {
      // A newer clipboard offer replaces the old one, and so does a repeated message. Two reports
      // with the same words can still have different details.
      const next = list.filter((old) => notice.kind === "offer" ? old.kind !== "offer" : old.text !== notice.text || old.action);
      const messages = next.filter((old) => old.kind !== "offer");
      if (notice.kind !== "offer" && messages.length >= maxMessages) {
        // Only a newer error may push out an error that was not dismissed.
        const oldest = messages.find((old) => old.kind === "ok") ?? (notice.kind === "error" ? messages[0] : undefined);
        if (!oldest) return next;
        next.splice(next.indexOf(oldest), 1);
      }
      return [...next, { ...notice, id }];
    });
    return id;
  }, []);
  const fail = useCallback((err: unknown) => notify({ kind: "error", text: message(err) }), [notify]);
  return { notices, notify, dismiss, fail };
}

/** Notices is the one stack of messages, bottom right. paused stops the timers behind a dialog. */
export default function Notices({ notices, paused, onDismiss }: { notices: Notice[]; paused: boolean; onDismiss: (id: number) => void }) {
  const { t } = useI18n();
  const [hovered, setHovered] = useState(false);
  const [focused, setFocused] = useState(false);
  // A message that appears while this window is in the background waits to be seen.
  const [away, setAway] = useState(() => !document.hasFocus());
  useEffect(() => {
    const update = () => setAway(!document.hasFocus());
    window.addEventListener("focus", update);
    window.addEventListener("blur", update);
    return () => {
      window.removeEventListener("focus", update);
      window.removeEventListener("blur", update);
    };
  }, []);
  const stack = useRef<HTMLElement>(null);
  useEffect(() => {
    // Removing the notice under the pointer or with the focus sends no leave or blur event.
    setHovered(stack.current!.matches(":hover"));
    setFocused(stack.current!.contains(document.activeElement));
    stack.current!.scrollTop = stack.current!.scrollHeight; // the newest is last
  }, [notices]);
  return (
    <section
      ref={stack}
      className="notices"
      aria-label={t("notice.region")}
      aria-live="polite"
      onMouseEnter={() => setHovered(true)}
      onMouseLeave={() => setHovered(false)}
      onFocus={() => setFocused(true)}
      onBlur={(event) => {
        if (!event.currentTarget.contains(event.relatedTarget)) setFocused(false);
      }}
    >
      {notices.map((notice) => (
        <NoticeCard key={notice.id} notice={notice} paused={paused || hovered || focused || away} onDismiss={onDismiss} />
      ))}
    </section>
  );
}

function NoticeCard({ notice, paused, onDismiss }: { notice: Notice; paused: boolean; onDismiss: (id: number) => void }) {
  const { t } = useI18n();
  const { ref } = useFocusFallback<HTMLDivElement>();
  const { id, kind, text, detail, action } = notice;
  const remaining = useRef(visibleMs);
  const Icon = icons[kind];
  useEffect(() => {
    if (paused || kind !== "ok") return;
    const started = performance.now();
    const timer = window.setTimeout(() => onDismiss(id), remaining.current);
    return () => {
      window.clearTimeout(timer);
      remaining.current -= performance.now() - started;
    };
  }, [id, kind, onDismiss, paused]);
  return (
    <div ref={ref} className={`notice ${kind}`} role={kind === "error" ? "alert" : undefined}>
      <Icon size={16} aria-hidden="true" />
      <div className="notice-text">
        <span>{text}</span>
        {detail && <span className="hint">{detail}</span>}
      </div>
      {action && (
        <button
          type="button"
          className="small"
          aria-haspopup={action.opensDialog ? "dialog" : undefined}
          onClick={() => {
            action.run();
            if (kind === "offer") onDismiss(id);
          }}
        >
          {action.label}
        </button>
      )}
      <button type="button" className="icon ghost small" aria-label={t("common.dismiss")} title={t("common.dismiss")} onClick={() => onDismiss(id)}>
        <X size={14} />
      </button>
    </div>
  );
}
