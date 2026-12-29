import { useEffect, useState } from "react";
import { type Item, type ItemState, useItems, useLiveUpdates, useStatus } from "./api";
import { ApprovalScreen } from "./ApprovalScreen";
import { NewItemDialog, NewTaskDialog, ProjectsDialog } from "./dialogs";
import { ItemPanel } from "./ItemPanel";
import { TasksView } from "./TasksView";
import { type Theme, useTheme } from "./theme";
import { age, kindLabel, stateLabel, stepOf, useNow } from "./ui";

interface Column {
  label: string;
  states: ItemState[];
}

const waiting: Column = { label: "Waiting", states: ["blocked", "in_review"] };
const columns: Column[] = [
  { label: "Queued", states: ["queued"] },
  { label: "Running", states: ["running"] },
  { label: "Needs you", states: ["needs_input", "awaiting_approval"] },
  { label: "Done", states: ["done"] },
  { label: "Failed", states: ["failed"] },
];

interface Route {
  view: "items" | "tasks" | "review";
  id: number | null;
}

/** The view is in the URL, thus a reload and the back button keep it. */
function useRoute(): Route {
  const read = (): Route => {
    const [, view, id] = /^#\/(items|tasks|review)(?:\/(\d+))?$/.exec(location.hash) ?? [];
    return { view: (view as Route["view"]) ?? "items", id: Number(id) || null };
  };
  const [route, setRoute] = useState(read);
  useEffect(() => {
    const update = () => setRoute(read());
    addEventListener("hashchange", update);
    return () => removeEventListener("hashchange", update);
  }, []);
  return route;
}

const go = (path: string) => (location.hash = `#/${path}`);

export function App() {
  const connected = useLiveUpdates();
  const { view, id } = useRoute();
  const [theme, setTheme] = useTheme();
  const [dialog, setDialog] = useState<"item" | "task" | "projects" | null>(null);

  return (
    <div className="app">
      <header>
        <h1>Orchestra</h1>
        <nav>
          <a href="#/items" aria-current={view === "items" ? "page" : undefined}>
            Items
          </a>
          <a href="#/tasks" aria-current={view === "tasks" ? "page" : undefined}>
            Tasks
          </a>
        </nav>
        <StatusBar connected={connected} />
        <select aria-label="Theme" title="Theme" value={theme} onChange={(e) => setTheme(e.target.value as Theme)}>
          <option value="light dark">System theme</option>
          <option value="light">Light</option>
          <option value="dark">Dark</option>
        </select>
        <button onClick={() => setDialog("projects")}>Projects</button>
        <button onClick={() => setDialog("item")}>New item</button>
        <button className="primary" onClick={() => setDialog("task")}>
          New task
        </button>
      </header>
      {view === "items" && <Board selected={id} />}
      {view === "tasks" && <TasksView selected={id} />}
      {view === "review" && id && <ApprovalScreen key={id} id={id} />}
      {dialog === "item" && (
        <NewItemDialog
          onClose={() => setDialog(null)}
          onProjects={() => setDialog("projects")}
          onCreated={(item) => {
            setDialog(null);
            go(`items/${item.id}`);
          }}
        />
      )}
      {dialog === "task" && (
        <NewTaskDialog
          onClose={() => setDialog(null)}
          onCreated={(task) => {
            setDialog(null);
            go(`tasks/${task.id}`);
          }}
        />
      )}
      {dialog === "projects" && <ProjectsDialog onClose={() => setDialog(null)} />}
    </div>
  );
}

function Board({ selected }: { selected: number | null }) {
  const items = useItems();
  const [showWaiting, setShowWaiting] = useState(false);
  const [showCancelled, setShowCancelled] = useState(false);
  const count = (states: ItemState[]) => items.data?.filter((i) => states.includes(i.state)).length ?? 0;
  const shown = [...(showWaiting ? [waiting] : []), ...columns, ...(showCancelled ? [{ label: "Cancelled", states: ["cancelled" as const] }] : [])];
  return (
    <>
      <div className="filters">
        <label className="toggle">
          <input type="checkbox" checked={showWaiting} onChange={(e) => setShowWaiting(e.target.checked)} />
          Show waiting ({count(waiting.states)})
        </label>
        <label className="toggle">
          <input type="checkbox" checked={showCancelled} onChange={(e) => setShowCancelled(e.target.checked)} />
          Show cancelled ({count(["cancelled"])})
        </label>
      </div>
      <div className="body">
        <main className="board">
          {items.error && <p className="error">{items.error.message}</p>}
          {shown.map(({ states, label }) => {
            const list = items.data?.filter((i) => states.includes(i.state)) ?? [];
            if (label === "Queued") list.sort((a, b) => b.priority - a.priority || a.id - b.id);
            return (
              <section key={label} className="column" aria-label={label}>
                <h2>
                  {label} <span className="count">{list.length}</span>
                </h2>
                {list.map((item) => (
                  <Card key={item.id} item={item} selected={item.id === selected} />
                ))}
              </section>
            );
          })}
        </main>
        {selected && <ItemPanel key={selected} id={selected} onClose={() => go("items")} />}
      </div>
    </>
  );
}

function Card({ item, selected }: { item: Item; selected: boolean }) {
  const now = useNow();
  const kind = item.state === "needs_input" ? item.run?.needs_input_kind : undefined;
  const gate = ["awaiting_approval", "in_review", "blocked"].includes(item.state);
  const step = stepOf(item);
  return (
    <a className={`card ${item.state}`} aria-current={selected || undefined} href={item.state === "awaiting_approval" ? `#/review/${item.id}` : `#/items/${item.id}`}>
      <strong>{item.title}</strong>
      {step && <span className="meta">{step}</span>}
      {kind && <span className="kind">{kindLabel[kind]}</span>}
      {gate && <span className="kind">{stateLabel[item.state]}</span>}
      <span className="meta">
        #{item.id} · {item.project} · {age(item.created_at, now)}
        {item.model && ` · ${item.model}`}
        {item.priority !== 0 && ` · priority ${item.priority}`}
      </span>
    </a>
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
