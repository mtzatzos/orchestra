import { useMutation, useQueryClient } from "@tanstack/react-query";
import { type FormEvent, useState } from "react";
import { api, type Item, projectsKey, type Task, useProjects, useStatus, useWorkflows } from "./api";
import { Dialog } from "./ui";

const text = (form: FormData, name: string) => String(form.get(name) ?? "").trim();

export function NewItemDialog(props: { onClose: () => void; onProjects: () => void; onCreated: (item: Item) => void }) {
  const projects = useProjects();
  const { data: status } = useStatus();
  const add = useMutation({ mutationFn: api.addItem, onSuccess: props.onCreated });
  const submit = (e: FormEvent<HTMLFormElement>) => {
    e.preventDefault();
    const form = new FormData(e.currentTarget);
    add.mutate({
      project: text(form, "project"),
      title: text(form, "title"),
      prompt: text(form, "prompt"),
      priority: Number(text(form, "priority")) || 0,
      permission_mode: text(form, "mode"),
      model: text(form, "model"),
    });
  };
  return (
    <Dialog title="New item" onClose={props.onClose}>
      {projects.data?.length === 0 ? (
        <p>
          There is no project. <button onClick={props.onProjects}>Register a project</button>
        </p>
      ) : (
        <form onSubmit={submit}>
          <label>
            Project
            <select name="project" required>
              {projects.data?.map((p) => <option key={p.id}>{p.name}</option>)}
            </select>
          </label>
          <label>
            Title
            <input name="title" required autoFocus />
          </label>
          <label>
            Prompt
            <textarea name="prompt" required rows={8} />
          </label>
          <div className="row">
            <label>
              Priority
              <input name="priority" type="number" step="1" defaultValue={0} />
            </label>
            <label>
              Permission mode
              <select name="mode" key={status?.default_permission_mode} defaultValue={status?.default_permission_mode}>
                {status?.permission_modes.map((m) => <option key={m}>{m}</option>)}
              </select>
            </label>
            <label>
              Model
              <input name="model" placeholder="Default" />
            </label>
          </div>
          {add.error && <p className="error">{add.error.message}</p>}
          <button className="primary" disabled={add.isPending}>
            Create
          </button>
        </form>
      )}
    </Dialog>
  );
}

export function NewTaskDialog(props: { onClose: () => void; onCreated: (task: Task) => void }) {
  const projects = useProjects();
  const [chosenProject, setProject] = useState("");
  const project = chosenProject || (projects.data?.[0]?.name ?? "");
  const workflows = useWorkflows(project);
  const [chosen, setChosen] = useState("");
  const info = workflows.data?.find((w) => w.name === chosen) ?? workflows.data?.find((w) => !w.error);
  const add = useMutation({ mutationFn: api.addTask, onSuccess: props.onCreated });
  const submit = (e: FormEvent<HTMLFormElement>) => {
    e.preventDefault();
    if (!info) return;
    const form = new FormData(e.currentTarget);
    const input = Object.fromEntries(info.workflow.inputs.map((i) => [i.name, text(form, `input.${i.name}`)]));
    add.mutate({ project, workflow: info.name, title: text(form, "title"), input });
  };
  return (
    <Dialog title="New task" onClose={props.onClose}>
      <form onSubmit={submit}>
        <div className="row">
          <label>
            Project
            <select value={project} onChange={(e) => setProject(e.target.value)} required>
              {projects.data?.map((p) => <option key={p.id}>{p.name}</option>)}
            </select>
          </label>
          <label>
            Workflow
            <select value={info?.name ?? ""} onChange={(e) => setChosen(e.target.value)} required>
              {workflows.data?.map((w) => (
                <option key={w.name} value={w.name}>
                  {w.name}
                  {w.error ? " (has an error)" : ""}
                </option>
              ))}
            </select>
          </label>
        </div>
        {workflows.error && <p className="error">{workflows.error.message}</p>}
        {workflows.data?.length === 0 && (
          <p className="meta">
            This project has no workflows. Add a file <code>.orchestra/workflows/&lt;name&gt;.yaml</code> to the repository.
          </p>
        )}
        {info && (
          <p className="meta">
            {info.description && `${info.description}. `}
            From the {info.origin === "project" ? "repository" : "user directory"}: <code>{info.path}</code>
          </p>
        )}
        {info?.error ? (
          <p className="error">{info.error}</p>
        ) : (
          info && (
            <>
              <p className="meta">Steps: {info.workflow.steps.map((s) => s.id).join(" → ")}</p>
              <label>
                Title
                <input name="title" required autoFocus />
              </label>
              {info.workflow.inputs.map((i) => (
                <label key={`${info.name}.${i.name}`}>
                  {i.label}
                  {i.type === "text" ? <textarea name={`input.${i.name}`} required rows={6} /> : <input name={`input.${i.name}`} required />}
                </label>
              ))}
              {add.error && <p className="error">{add.error.message}</p>}
              <button className="primary" disabled={add.isPending}>
                Start
              </button>
            </>
          )
        )}
      </form>
    </Dialog>
  );
}

export function ProjectsDialog({ onClose }: { onClose: () => void }) {
  const client = useQueryClient();
  const projects = useProjects();
  const onSuccess = () => client.invalidateQueries({ queryKey: projectsKey });
  const add = useMutation({ mutationFn: api.addProject, onSuccess });
  const remove = useMutation({ mutationFn: api.removeProject, onSuccess });
  const [formKey, setFormKey] = useState(0); // a new key makes the form empty
  const submit = (e: FormEvent<HTMLFormElement>) => {
    e.preventDefault();
    const form = new FormData(e.currentTarget);
    add.mutate(
      { name: text(form, "name"), repo_path: text(form, "path"), base_branch: text(form, "base") },
      { onSuccess: () => setFormKey((k) => k + 1) },
    );
  };
  return (
    <Dialog title="Projects" onClose={onClose}>
      <ul className="projects">
        {projects.data?.map((p) => (
          <li key={p.id}>
            <div>
              <strong>{p.name}</strong> <span className="meta">{p.base_branch}</span>
              <code>{p.repo_path}</code>
            </div>
            <button disabled={remove.isPending} onClick={() => remove.mutate(p.id)}>
              Remove
            </button>
          </li>
        ))}
      </ul>
      {remove.error && <p className="error">{remove.error.message}</p>}
      <form key={formKey} onSubmit={submit}>
        <h3>Register a project</h3>
        <div className="row">
          <label>
            Name
            <input name="name" required />
          </label>
          <label>
            Base branch
            <input name="base" required defaultValue="main" />
          </label>
        </div>
        <label>
          Path of the repository
          <input name="path" required placeholder="/Users/you/code/project" pattern="/.*" title="An absolute path" />
        </label>
        {add.error && <p className="error">{add.error.message}</p>}
        <button className="primary" disabled={add.isPending}>
          Register
        </button>
      </form>
    </Dialog>
  );
}
