import { useMutation } from "@tanstack/react-query";
import { useState } from "react";
import { api, ApiError, type Item, type Step, type Task, useTaskEvents, useTasks } from "./api";
import { EventList } from "./ItemPanel";
import { age, stateLabel, useNow } from "./ui";

/** Each task as a pipeline. The selected task also shows its timeline. */
export function TasksView({ selected }: { selected: number | null }) {
  const tasks = useTasks();
  const [showSingle, setShowSingle] = useState(false);
  const isPlain = (t: Task) => t.workflow.name === "single";
  const shown = tasks.data?.filter((t) => showSingle || !isPlain(t) || t.id === selected) ?? [];
  return (
    <>
      <div className="filters">
        <label className="toggle">
          <input type="checkbox" checked={showSingle} onChange={(e) => setShowSingle(e.target.checked)} />
          Show plain items ({tasks.data?.filter(isPlain).length ?? 0})
        </label>
      </div>
      <main className="tasks">
        {tasks.error && <p className="error">{tasks.error.message}</p>}
        {tasks.data && shown.length === 0 && <p className="meta">There are no tasks. Start one with “New task”.</p>}
        {shown.map((t) => (
          <TaskRow key={t.id} task={t} open={t.id === selected} />
        ))}
      </main>
    </>
  );
}

function TaskRow({ task, open }: { task: Task; open: boolean }) {
  const now = useNow();
  const action = useMutation({ mutationFn: (name: "cancel" | "retry" | "cleanup") => api.taskAction(task.id, name) });
  const remove = useMutation({
    mutationFn: (discard: boolean) => api.deleteTask(task.id, discard),
    onSuccess: () => open && (location.hash = "#/tasks"),
  });
  const mustDiscard = remove.error instanceof ApiError && remove.error.code === "uncommitted";
  const active = task.state === "running" || task.state === "needs_input";
  const canRetry = task.items.some((i) => i.state === "failed" || i.state === "cancelled");
  return (
    <section className="task" aria-label={task.title}>
      <div className="task-head">
        <a href={open ? "#/tasks" : `#/tasks/${task.id}`} aria-expanded={open}>
          <strong>{task.title}</strong>
        </a>
        <span className={`badge ${task.state}`}>{stateLabel[task.state]}</span>
        <span className="meta">
          Task {task.id} · {task.workflow.name} · {task.project} · {age(task.created_at, now)}
        </span>
        <span className="actions">
          {canRetry && (
            <button disabled={action.isPending} onClick={() => action.mutate("retry")}>
              Retry
            </button>
          )}
          {active && (
            <button disabled={action.isPending} onClick={() => action.mutate("cancel")}>
              Cancel task
            </button>
          )}
          {!active && open && task.worktree_path && (
            <button
              disabled={action.isPending}
              onClick={() => confirm("Close the terminals of this task and remove its worktree? The branch stays.") && action.mutate("cleanup")}
            >
              Clean up
            </button>
          )}
          {!active && open && (
            <button
              disabled={remove.isPending}
              onClick={() => confirm("Delete this task with its history, terminals and worktree? The branch stays.") && remove.mutate(false)}
            >
              Delete
            </button>
          )}
        </span>
      </div>
      {action.error && <p className="error">{action.error.message}</p>}
      {remove.error && (
        <p className="error">
          {remove.error.message}{" "}
          {mustDiscard && (
            <button disabled={remove.isPending} onClick={() => remove.mutate(true)}>
              Discard the changes and delete
            </button>
          )}
        </p>
      )}
      <ol className="pipeline">
        {task.workflow.steps.map((step) => (
          <StepColumn key={step.id} step={step} items={task.items.filter((i) => i.step_id === step.id)} />
        ))}
      </ol>
      {open && <TaskDetails task={task} />}
    </section>
  );
}

const gateLabel = { none: "", human: "You approve", conductor: "Conductor reviews" };

function StepColumn({ step, items }: { step: Step; items: Item[] }) {
  const gated = items.find((i) => i.state === "awaiting_approval");
  const label = gated ? gateLabel.human : gateLabel[step.gate]; // the conductor can ask the user
  return (
    <li>
      <h3>{step.id}</h3>
      {items.map((i) => (
        <a key={i.id} className={`card ${i.state}`} href={i.state === "awaiting_approval" ? `#/review/${i.id}` : `#/items/${i.id}`}>
          <span>{i.title}</span>
          <span className={`badge ${i.state}`}>{stateLabel[i.state]}</span>
          <span className="meta">
            #{i.id} · {i.model || "default model"}
            {i.run && i.run.round > 1 && ` · round ${i.run.round}`}
          </span>
        </a>
      ))}
      {step.gate !== "none" && (
        <span className="gate">{gated ? <a href={`#/review/${gated.id}`}>{label}</a> : label}</span>
      )}
    </li>
  );
}

function TaskDetails({ task }: { task: Task }) {
  const { data: events } = useTaskEvents(task.id);
  const steps = new Map(task.items.map((i) => [i.id, i.step_id]));
  return (
    <div className="task-details">
      {task.branch && (
        <dl className="run">
          <dt>Branch</dt>
          <dd>
            <code>{task.branch}</code>
          </dd>
          <dt>Worktree</dt>
          <dd>
            <code>{task.worktree_path}</code>
          </dd>
        </dl>
      )}
      {Object.entries(task.input).map(([name, value]) => (
        <details key={name}>
          <summary>{task.workflow.inputs.find((i) => i.name === name)?.label ?? name}</summary>
          <pre className="prompt">{value}</pre>
        </details>
      ))}
      <EventList events={events} label={(e) => `#${e.work_item_id} ${steps.get(e.work_item_id) ?? ""}`} />
    </div>
  );
}
