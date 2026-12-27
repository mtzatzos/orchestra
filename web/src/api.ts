// Types and calls of the orc HTTP API. The live updates come from useLiveUpdates.
import { type QueryClient, useQuery, useQueryClient } from "@tanstack/react-query";
import { useEffect, useState } from "react";

export type ItemState = "queued" | "running" | "needs_input" | "done" | "failed" | "cancelled";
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
  state: string;
  block: { block_id: string } | null;
  worktree_path: string;
  branch: string;
  needs_input_kind?: InputKind;
  needs_input_detail?: string;
  result: { status: string; summary: string } | null;
  commits: number | null;
  error?: string;
  started_at: string;
  finished_at: string | null;
}

export interface Item {
  id: number;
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

async function call<T>(method: string, path: string, body?: unknown): Promise<T> {
  const res = await fetch(`/api${path}`, {
    method,
    headers: { "Content-Type": "application/json" },
    body: body === undefined ? undefined : JSON.stringify(body),
  });
  const data = await res.json().catch(() => null);
  if (!res.ok) throw new Error(data?.error?.message ?? `${res.status} ${res.statusText}`);
  return data as T;
}

export interface NewItem {
  project: string;
  title: string;
  prompt: string;
  priority: number;
  permission_mode: string;
}

export const api = {
  addItem: (item: NewItem) => call<Item>("POST", "/items", { ...item, source: "ui" }),
  reply: (id: number, reply: { text: string } | { keys: string[] }) => call("POST", `/items/${id}/reply`, reply),
  cancel: (id: number) => call("POST", `/items/${id}/cancel`),
  retry: (id: number) => call("POST", `/items/${id}/retry`),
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
};

export const projectsKey = keys.projects;

export const useStatus = () => useQuery({ queryKey: keys.status, queryFn: () => call<Status>("GET", "/status") });
export const useProjects = () => useQuery({ queryKey: keys.projects, queryFn: () => call<Project[]>("GET", "/projects") });
export const useItems = () => useQuery({ queryKey: keys.items, queryFn: () => call<Item[]>("GET", "/items") });
export const useItem = (id: number) =>
  useQuery({ queryKey: keys.item(id), queryFn: () => call<ItemDetail>("GET", `/items/${id}`) });
export const useEvents = (id: number) =>
  useQuery({ queryKey: keys.events(id), queryFn: () => call<TimelineEvent[]>("GET", `/items/${id}/events`) });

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
  client.setQueryData<ItemDetail>(keys.item(item.id), (old) => {
    if (!old) return old;
    const run = item.run;
    const runs = run ? [run, ...old.runs.filter((r) => r.id !== run.id)] : old.runs;
    return { ...item, runs };
  });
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
