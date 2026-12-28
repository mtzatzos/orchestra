import { type ReactNode, useEffect, useRef, useState } from "react";
import type { InputKind, Item, ItemState, TaskState } from "./api";

export const kindLabel: Record<InputKind, string> = {
  message: "Waits for a message",
  question: "Asks a question",
  permission: "Asks for permission",
};

export const stateLabel: Record<ItemState | TaskState, string> = {
  blocked: "Waits for a step",
  queued: "Queued",
  running: "Running",
  needs_input: "Needs you",
  awaiting_approval: "Needs approval",
  in_review: "In review",
  done: "Done",
  failed: "Failed",
  cancelled: "Cancelled",
};

/** The task and the step of an item. A plain item has no interesting step. */
export function stepOf(item: Item): string {
  return item.step_id === "main" ? "" : `${item.task_title} · ${item.step_id}`;
}

/** The current time. It changes each second. */
export function useNow(): number {
  const [now, setNow] = useState(Date.now);
  useEffect(() => {
    const timer = setInterval(() => setNow(Date.now()), 1000);
    return () => clearInterval(timer);
  }, []);
  return now;
}

export function age(since: string, now: number): string {
  const s = Math.max(0, Math.round((now - Date.parse(since)) / 1000));
  if (s < 60) return `${s} s`;
  if (s < 3600) return `${Math.floor(s / 60)} min`;
  if (s < 86400) return `${Math.floor(s / 3600)} h`;
  return `${Math.floor(s / 86400)} d`;
}

export function Dialog({ title, onClose, children }: { title: string; onClose: () => void; children: ReactNode }) {
  const ref = useRef<HTMLDialogElement>(null);
  useEffect(() => {
    const dialog = ref.current;
    dialog?.showModal();
    return () => dialog?.close();
  }, []);
  return (
    <dialog ref={ref} aria-label={title} onCancel={(e) => (e.preventDefault(), onClose())}>
      <div className="dialog-head">
        <h2>{title}</h2>
        <button className="quiet" onClick={onClose} aria-label="Close">
          ×
        </button>
      </div>
      {children}
    </dialog>
  );
}
