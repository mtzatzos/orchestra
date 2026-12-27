import { useMutation, useQueryClient } from "@tanstack/react-query";
import { type FormEvent, useState } from "react";
import { api, type Item, projectsKey, useProjects, useStatus } from "./api";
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
