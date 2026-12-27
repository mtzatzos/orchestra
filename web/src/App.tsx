import { useEffect, useState } from "react";
import { type Item, type ItemState, useItems, useLiveUpdates, useStatus } from "./api";
import { NewItemDialog, ProjectsDialog } from "./dialogs";
import { ItemPanel } from "./ItemPanel";
import { age, kindLabel, useNow } from "./ui";

const columns: { state: ItemState; label: string }[] = [
  { state: "queued", label: "Queued" },
  { state: "running", label: "Running" },
  { state: "needs_input", label: "Needs you" },
  { state: "done", label: "Done" },
  { state: "failed", label: "Failed" },
];

/** The selected item is in the URL, thus a reload and the back button keep it. */
function useSelectedItem(): [number | null, (id: number | null) => void] {
  const read = () => Number(/^#\/items\/(\d+)$/.exec(location.hash)?.[1] ?? 0) || null;
  const [id, setId] = useState(read);
  useEffect(() => {
    const update = () => setId(read());
    addEventListener("hashchange", update);
    return () => removeEventListener("hashchange", update);
  }, []);
  return [id, (next) => (location.hash = next ? `#/items/${next}` : "#/")];
}

export function App() {
  const connected = useLiveUpdates();
  const items = useItems();
  const [selected, select] = useSelectedItem();
  const [showCancelled, setShowCancelled] = useState(false);
  const [dialog, setDialog] = useState<"item" | "projects" | null>(null);
  const shown = showCancelled ? [...columns, { state: "cancelled" as const, label: "Cancelled" }] : columns;
  const cancelled = items.data?.filter((i) => i.state === "cancelled").length ?? 0;

  return (
    <div className="app">
      <header>
        <h1>Orchestra</h1>
        <StatusBar connected={connected} />
        <label className="toggle">
          <input type="checkbox" checked={showCancelled} onChange={(e) => setShowCancelled(e.target.checked)} />
          Show cancelled ({cancelled})
        </label>
        <button onClick={() => setDialog("projects")}>Projects</button>
        <button className="primary" onClick={() => setDialog("item")}>
          New item
        </button>
      </header>
      <div className="body">
        <main className="board">
          {items.error && <p className="error">{items.error.message}</p>}
          {shown.map(({ state, label }) => {
            const list = items.data?.filter((i) => i.state === state) ?? [];
            if (state === "queued") list.sort((a, b) => b.priority - a.priority || a.id - b.id);
            return (
              <section key={state} className={`column ${state}`} aria-label={label}>
                <h2>
                  {label} <span className="count">{list.length}</span>
                </h2>
                {list.map((item) => (
                  <Card key={item.id} item={item} selected={item.id === selected} onSelect={() => select(item.id)} />
                ))}
              </section>
            );
          })}
        </main>
        {selected && <ItemPanel key={selected} id={selected} onClose={() => select(null)} />}
      </div>
      {dialog === "item" && (
        <NewItemDialog
          onClose={() => setDialog(null)}
          onProjects={() => setDialog("projects")}
          onCreated={(item) => {
            setDialog(null);
            select(item.id);
          }}
        />
      )}
      {dialog === "projects" && <ProjectsDialog onClose={() => setDialog(null)} />}
    </div>
  );
}

function Card({ item, selected, onSelect }: { item: Item; selected: boolean; onSelect: () => void }) {
  const now = useNow();
  const kind = item.run?.needs_input_kind;
  return (
    <button className="card" aria-pressed={selected} onClick={onSelect}>
      <strong>{item.title}</strong>
      {kind && <span className={`kind ${kind}`}>{kindLabel[kind]}</span>}
      <span className="meta">
        #{item.id} · {item.project} · {age(item.created_at, now)}
        {item.priority !== 0 && ` · priority ${item.priority}`}
      </span>
    </button>
  );
}

function StatusBar({ connected }: { connected: boolean }) {
  const { data: status } = useStatus();
  const now = useNow();
  if (!connected) return <p className="status bad">No connection to orc. Trying again…</p>;
  if (!status) return <p className="status" />;
  const quiet = status.last_tick ? (now - Date.parse(status.last_tick)) / 1000 : 0;
  const late = quiet > status.tick_seconds * 3 + 10;
  return (
    <p className="status">
      <span className={late ? "dot bad" : "dot"} />
      {late ? `Loop is late (${Math.round(quiet)} s)` : "Loop runs"}
      <span>
        {status.active_runs} of {status.capacity} agents
      </span>
      <span className={status.rex_reachable ? "" : "bad"} title={status.rex_error}>
        {status.rex_reachable ? "Rex connected" : status.last_tick ? "Rex cannot be reached" : "Starting"}
      </span>
    </p>
  );
}
