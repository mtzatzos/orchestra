import { useMutation } from "@tanstack/react-query";
import { useState } from "react";
import { api, type ItemDetail, useArtifact, useArtifacts, useChanges, useItem } from "./api";
import { stateLabel, stepOf } from "./ui";

/** What is selected in the first column. */
type Selection = { artifact: number } | { change: string } | null;

export function ApprovalScreen({ id }: { id: number }) {
  const { data: item, error } = useItem(id);
  if (error) return <main className="error">{error.message}</main>;
  if (!item?.run) return <main />;
  return <Review key={item.run.round} item={item} round={item.run.round} />;
}

function Review({ item, round }: { item: ItemDetail; round: number }) {
  const artifacts = useArtifacts(item.id, round);
  const changes = useChanges(item.id, round);
  const [chosen, setChosen] = useState<Selection>(null);
  const first = artifacts.data?.artifacts[0];
  const firstChange = changes.data?.files[0];
  const selection: Selection = chosen ?? (first ? { artifact: first.id } : firstChange ? { change: firstChange.path } : null);
  const change = selection && "change" in selection ? changes.data?.files.find((f) => f.path === selection.change) : undefined;
  return (
    <main className="review">
      <nav className="files" aria-label="Files">
        <h3>Artifacts of round {round}</h3>
        {artifacts.data?.artifacts.length === 0 && <p className="meta">No artifacts changed.</p>}
        {artifacts.data?.artifacts.map((a) => (
          <button key={a.id} aria-pressed={selection !== null && "artifact" in selection && selection.artifact === a.id} onClick={() => setChosen({ artifact: a.id })}>
            {a.path}
          </button>
        ))}
        <h3>Code change</h3>
        {changes.data?.files.length === 0 && <p className="meta">No files changed.</p>}
        {changes.data?.files.map((f) => (
          <button key={f.path} aria-pressed={change === f} onClick={() => setChosen({ change: f.path })}>
            {f.path} <span className="meta">{f.status}</span>
          </button>
        ))}
      </nav>
      <section className="preview" aria-label="Preview">
        {selection && "artifact" in selection && <ArtifactPreview item={item.id} artifact={selection.artifact} />}
        {change && <pre className="raw">{change.patch ?? "This file is binary or too large to show."}</pre>}
      </section>
      <Decision item={item} />
    </main>
  );
}

function ArtifactPreview({ item, artifact }: { item: number; artifact: number }) {
  const { data, error } = useArtifact(item, artifact);
  if (error) return <p className="error">{error.message}</p>;
  if (!data) return null;
  return <pre className="raw">{data.content ?? `This file is binary or too large to show (${data.size} bytes).`}</pre>;
}

function Decision({ item }: { item: ItemDetail }) {
  const [comment, setComment] = useState("");
  const leave = () => (location.hash = `#/tasks/${item.task_id}`);
  const approve = useMutation({ mutationFn: () => api.approve(item.id), onSuccess: leave });
  const request = useMutation({ mutationFn: () => api.requestChanges(item.id, comment), onSuccess: leave });
  const pending = approve.isPending || request.isPending;
  const error = approve.error ?? request.error;
  return (
    <aside className="decision" aria-label="Decision">
      <div>
        <span className={`badge ${item.state}`}>{stateLabel[item.state]}</span>
        <h2>{item.title}</h2>
        <p className="meta">
          <a href={`#/items/${item.id}`}>#{item.id}</a> · <a href={`#/tasks/${item.task_id}`}>{stepOf(item) || "Task"}</a>
        </p>
      </div>
      {item.run?.result && <p className="summary">{item.run.result.summary}</p>}
      {item.state === "awaiting_approval" && item.run?.needs_input_detail && <p className="detail reply">{item.run.needs_input_detail}</p>}
      {item.criteria && (
        <div>
          <h3>Criteria</h3>
          <p className="summary">{item.criteria.trim()}</p>
        </div>
      )}
      {item.state === "awaiting_approval" && (
        <>
          <textarea aria-label="General comment" rows={4} placeholder="General comment for the agent" value={comment} onChange={(e) => setComment(e.target.value)} />
          {error && <p className="error">{error.message}</p>}
          <div className="actions">
            <button disabled={pending || !comment.trim()} onClick={() => request.mutate()}>
              Request changes
            </button>
            <button className="primary" disabled={pending} onClick={() => approve.mutate()}>
              Approve
            </button>
          </div>
        </>
      )}
    </aside>
  );
}
