// Types and calls of the orc HTTP API. The live updates come from useLiveUpdates.
import { type QueryClient, useQuery, useQueryClient } from "@tanstack/react-query";
import { useEffect, useState } from "react";

export type ItemState =
  | "blocked"
  | "queued"
  | "running"
  | "needs_input"
  | "awaiting_approval"
  | "in_review"
  | "done"
  | "failed"
  | "cancelled";
export type TaskState = "running" | "needs_input" | "done" | "failed" | "cancelled";
export type Gate = "none" | "human" | "conductor";
export type InputKind = "message" | "question" | "permission";

export interface Project {
  id: number;
  name: string;
  repo_path: string;
  base_branch: string;
}

export interface Run {
  id: number;
  attempt: number;
  round: number;
  model: string;
  state: string;
  block: { block_id: string } | null;
  worktree_path: string;
  branch: string;
  needs_input_kind?: InputKind;
  needs_input_detail?: string;
  result: { status: string; summary: string; questions?: OpenQuestion[] } | null;
  commits: number | null;
  error?: string;
  started_at: string;
  finished_at: string | null;
}

export interface Item {
  id: number;
  task_id: number;
  task_title: string;
  step_id: string;
  kind: "step" | "expand" | "conductor";
  position: number;
  model: string;
  gate: Gate;
  criteria: string;
  project: string;
  title: string;
  prompt: string;
  state: ItemState;
  priority: number;
  permission_mode: string;
  created_at: string;
  updated_at: string;
  run: Run | null;
}

export interface ItemDetail extends Item {
  runs: Run[];
}

export interface Step {
  id: string;
  title: string;
  gate: Gate;
  model: string;
  needs: string[];
  for_each?: { from: string };
}

export interface Workflow {
  name: string;
  description?: string;
  inputs: { name: string; type: "text" | "string"; label: string }[];
  steps: Step[];
}

export interface WorkflowInfo {
  name: string;
  description: string;
  origin: "project" | "user";
  path: string;
  error?: string;
  workflow: Workflow;
}

export interface Task {
  id: number;
  project: string;
  title: string;
  workflow: Workflow;
  input: Record<string, string>;
  state: TaskState;
  worktree_path: string;
  branch: string;
  created_at: string;
  items: Item[];
}

export interface Artifact {
  id: number;
  round: number;
  path: string;
  size: number;
  /** null when the file is binary or too large, and in lists. */
  content: string | null;
  /** The difference to the round patch_since, or to the start of the step. */
  patch?: string;
  patch_since?: number;
}

export interface Comment {
  id: number;
  work_item_id: number;
  round: number;
  path: string;
  line_start: number;
  line_end: number;
  quote: string;
  body: string;
  author: "user" | "conductor";
  state: "draft" | "sent" | "resolved";
  progress?: "addressed" | "unchanged" | "outdated";
}

/** A question of the agent to the reviewer. The first option is the recommended one. */
export interface OpenQuestion {
  question: string;
  options: string[] | null;
}

export interface NewComment {
  path: string;
  line_start: number;
  line_end: number;
  body: string;
}

export interface Entry {
  title: string;
  body: string;
}

/** The work items that a for_each step gets after the approval. */
export interface Expansion {
  step: string;
  from: string;
  entries: Entry[];
  edited: boolean;
  error?: string;
}

export interface Question {
  id: number;
  work_item_id: number;
  body: string;
  answer: string;
  detail?: string;
  state: "open" | "answered" | "unanswered";
}

export interface FileChange {
  path: string;
  status: "added" | "modified" | "deleted";
  patch: string | null;
}

export interface TimelineEvent {
  id: number;
  work_item_id: number;
  type: string;
  payload: Record<string, unknown>;
  created_at: string;
}

export interface Status {
  last_tick: string | null;
  tick_seconds: number;
  active_runs: number;
  capacity: number;
  rex_reachable: boolean;
  rex_error?: string;
  permission_modes: string[];
  default_permission_mode: string;
}

/** An error that the server explains. The code tells its kind. */
export class ApiError extends Error {
  constructor(
    message: string,
    readonly code: string,
  ) {
    super(message);
  }
}

async function call<T>(method: string, path: string, body?: unknown): Promise<T> {
  const res = await fetch(`/api${path}`, {
    method,
    headers: { "Content-Type": "application/json" },
    body: body === undefined ? undefined : JSON.stringify(body),
  });
  const data = await res.json().catch(() => null);
  if (!res.ok) throw new ApiError(data?.error?.message ?? `${res.status} ${res.statusText}`, data?.error?.code ?? "");
  return data as T;
}

export interface NewItem {
  project: string;
  title: string;
  prompt: string;
  priority: number;
  permission_mode: string;
  model: string;
}

export interface NewTask {
  project: string;
  workflow: string;
  title: string;
  input: Record<string, string>;
}

export const api = {
  addItem: (item: NewItem) => call<Item>("POST", "/items", { ...item, source: "ui" }),
  reply: (id: number, reply: { text: string } | { keys: string[] }) => call("POST", `/items/${id}/reply`, reply),
  cancel: (id: number) => call("POST", `/items/${id}/cancel`),
  retry: (id: number, model = "") => call("POST", `/items/${id}/retry`, { model }),
  approve: (id: number) => call("POST", `/items/${id}/approve`),
  requestChanges: (id: number, comment: string) => call("POST", `/items/${id}/request-changes`, { comment }),
  addComment: (id: number, comment: NewComment) => call<Comment>("POST", `/items/${id}/comments`, comment),
  /** Replaces an earlier answer to the question. An empty answer removes it. */
  saveAnswer: (id: number, question: string, answer: string) => call("PUT", `/items/${id}/answer`, { question, answer }),
  editComment: (id: number, body: string) => call<Comment>("PATCH", `/comments/${id}`, { body }),
  resolveComment: (id: number) => call<Comment>("PATCH", `/comments/${id}`, { state: "resolved" }),
  deleteComment: (id: number) => call("DELETE", `/comments/${id}`),
  saveExpansion: (id: number, step: string, entries: Entry[]) => call("PUT", `/items/${id}/expansion`, { step, entries }),
  ask: (id: number, body: string) => call<Question>("POST", `/items/${id}/questions`, { body }),
  addTask: (task: NewTask) => call<Task>("POST", "/tasks", { ...task, source: "ui" }),
  taskAction: (id: number, action: "cancel" | "retry" | "cleanup") => call("POST", `/tasks/${id}/${action}`),
  deleteTask: (id: number, discard: boolean) => call("DELETE", `/tasks/${id}?discard=${discard}`),
  addProject: (p: { name: string; repo_path: string; base_branch: string }) => call<Project>("POST", "/projects", p),
  removeProject: (id: number) => call("DELETE", `/projects/${id}`),
};

const keys = {
  status: ["status"] as const,
  projects: ["projects"] as const,
  items: ["items"] as const,
  item: (id: number) => ["item", id] as const,
  events: (id: number) => ["events", id] as const,
  terminal: (id: number) => ["terminal", id] as const,
  tasks: ["tasks"] as const,
  taskEvents: (id: number) => ["task-events", id] as const,
  /** Everything about the rounds of an item starts with this key. */
  round: (id: number) => ["round", id] as const,
};

export const projectsKey = keys.projects;

export const useStatus = () => useQuery({ queryKey: keys.status, queryFn: () => call<Status>("GET", "/status") });
export const useProjects = () => useQuery({ queryKey: keys.projects, queryFn: () => call<Project[]>("GET", "/projects") });
export const useItems = () => useQuery({ queryKey: keys.items, queryFn: () => call<Item[]>("GET", "/items") });
export const useItem = (id: number) =>
  useQuery({ queryKey: keys.item(id), queryFn: () => call<ItemDetail>("GET", `/items/${id}`) });
export const useEvents = (id: number) =>
  useQuery({ queryKey: keys.events(id), queryFn: () => call<TimelineEvent[]>("GET", `/items/${id}/events`) });

export const useTasks = () => useQuery({ queryKey: keys.tasks, queryFn: () => call<Task[]>("GET", "/tasks") });
export const useTaskEvents = (id: number) =>
  useQuery({ queryKey: keys.taskEvents(id), queryFn: () => call<TimelineEvent[]>("GET", `/tasks/${id}/events`) });
export const useWorkflows = (project: string) =>
  useQuery({
    queryKey: ["workflows", project],
    queryFn: () => call<WorkflowInfo[]>("GET", `/workflows?project=${encodeURIComponent(project)}`),
    enabled: project !== "",
    staleTime: 0, // the files change without a message
  });
export const useArtifacts = (id: number, round: number) =>
  useQuery({
    queryKey: [...keys.round(id), "artifacts", round],
    queryFn: () => call<{ artifacts: Artifact[] }>("GET", `/items/${id}/artifacts?round=${round}`),
  });
export const useArtifact = (id: number, artifact: number) =>
  useQuery({
    queryKey: [...keys.round(id), "artifact", artifact],
    queryFn: () => call<Artifact>("GET", `/items/${id}/artifacts/${artifact}?diff=prev`),
  });
export const useChanges = (id: number, round: number) =>
  useQuery({
    queryKey: [...keys.round(id), "changes", round],
    queryFn: () => call<{ files: FileChange[] }>("GET", `/items/${id}/changes?round=${round}`),
  });

export const useComments = (id: number) =>
  useQuery({ queryKey: [...keys.round(id), "comments"], queryFn: () => call<Comment[]>("GET", `/items/${id}/comments`) });
export const useExpansions = (id: number, round: number) =>
  useQuery({
    queryKey: [...keys.round(id), "expansion", round],
    queryFn: () => call<Expansion[]>("GET", `/items/${id}/expansion`),
    refetchOnWindowFocus: false, // the form keeps the changes of the user
  });
export const useQuestions = (id: number) =>
  useQuery({ queryKey: [...keys.round(id), "questions"], queryFn: () => call<Question[]>("GET", `/items/${id}/questions`) });

/** The terminal is read again every two seconds while the run is active. */
export const useTerminal = (id: number, enabled: boolean, active: boolean) =>
  useQuery({
    queryKey: keys.terminal(id),
    queryFn: () => call<{ content: string }>("GET", `/items/${id}/terminal`),
    enabled,
    refetchInterval: active ? 2000 : false,
  });

function upsertItem(client: QueryClient, item: Item) {
  client.setQueryData<Item[]>(keys.items, (list) => {
    if (!list) return list;
    return list.some((i) => i.id === item.id) ? list.map((i) => (i.id === item.id ? item : i)) : [item, ...list];
  });
  // The progress of the comments depends on the latest round.
  void client.invalidateQueries({ queryKey: [...keys.round(item.id), "comments"] });
  client.setQueryData<ItemDetail>(keys.item(item.id), (old) => {
    if (!old) return old;
    const run = item.run;
    const runs = run ? [run, ...old.runs.filter((r) => r.id !== run.id)] : old.runs;
    return { ...item, runs };
  });
}

function upsertTask(client: QueryClient, task: Task) {
  client.setQueryData<Task[]>(keys.tasks, (list) => {
    if (!list) return list;
    return list.some((t) => t.id === task.id) ? list.map((t) => (t.id === task.id ? task : t)) : [task, ...list];
  });
  void client.invalidateQueries({ queryKey: keys.taskEvents(task.id) });
}

/** Keeps the cache equal to the server. Returns false while there is no connection. */
export function useLiveUpdates(): boolean {
  const client = useQueryClient();
  const [connected, setConnected] = useState(true);
  useEffect(() => {
    const source = new EventSource("/api/stream");
    const on = <T,>(name: string, f: (data: T) => void) =>
      source.addEventListener(name, (e) => f(JSON.parse((e as MessageEvent<string>).data) as T));
    source.onopen = () => {
      setConnected(true);
      void client.invalidateQueries(); // changes can be missed before this moment
    };
    source.onerror = () => setConnected(false);
    on<Item>("item.created", (item) => upsertItem(client, item));
    on<Item>("item.updated", (item) => upsertItem(client, item));
    on<Task>("task.created", (task) => upsertTask(client, task));
    on<Task>("task.updated", (task) => upsertTask(client, task));
    on<{ id: number }>("task.deleted", ({ id }) => {
      client.setQueryData<Task[]>(keys.tasks, (list) => list?.filter((t) => t.id !== id));
      client.setQueryData<Item[]>(keys.items, (list) => list?.filter((i) => i.task_id !== id));
    });
    on<Comment>("comment.updated", (c) => void client.invalidateQueries({ queryKey: [...keys.round(c.work_item_id), "comments"] }));
    on<Question>("question.updated", (q) => {
      void client.invalidateQueries({ queryKey: [...keys.round(q.work_item_id), "questions"] });
    });
    on<Status>("status.updated", (status) => client.setQueryData(keys.status, status));
    on<TimelineEvent>("event.appended", (event) => {
      client.setQueryData<TimelineEvent[]>(keys.events(event.work_item_id), (list) =>
        !list || list.some((e) => e.id === event.id) ? list : [...list, event],
      );
      void client.invalidateQueries({ queryKey: keys.terminal(event.work_item_id) });
    });
    return () => source.close();
  }, [client]);
  return connected;
}
