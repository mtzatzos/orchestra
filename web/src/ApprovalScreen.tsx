import { useMutation } from "@tanstack/react-query";
import { type FormEvent, useState } from "react";
import { api, type Comment, type ItemDetail, useArtifact, useArtifacts, useChanges, useComments, useItem, useQuestions, useTerminal } from "./api";
import { CommentCard, LineView, linesOfPatch, linesOfText, RenderedView } from "./FileView";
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
  const comments = useComments(item.id).data ?? [];
  const [chosen, setChosen] = useState<Selection>(null);
  const first = artifacts.data?.artifacts[0];
  const firstChange = changes.data?.files[0];
  const selection: Selection = chosen ?? (first ? { artifact: first.id } : firstChange ? { change: firstChange.path } : null);
  const change = selection && "change" in selection ? changes.data?.files.find((f) => f.path === selection.change) : undefined;
  const isOpen = item.state === "awaiting_approval";
  // The line numbers of an earlier round do not agree with this one.
  const current = comments.filter((c) => c.round === round);
  const isArtifact = (path: string) => artifacts.data?.artifacts.some((a) => a.path === path);
  return (
    <main className="review">
      <nav className="files" aria-label="Files">
        <h3>Artifacts of round {round}</h3>
        {artifacts.data?.artifacts.length === 0 && <p className="meta">No artifacts changed.</p>}
        {artifacts.data?.artifacts.map((a) => (
          <button key={a.id} aria-pressed={selection !== null && "artifact" in selection && selection.artifact === a.id} onClick={() => setChosen({ artifact: a.id })}>
            {a.path} <Count comments={comments} path={a.path} />
          </button>
        ))}
        <h3>Code change</h3>
        {changes.data?.files.length === 0 && <p className="meta">No files changed.</p>}
        {changes.data?.files.map((f) => (
          <button key={f.path} aria-pressed={change === f} onClick={() => setChosen({ change: f.path })}>
            {f.path} <span className="meta">{f.status}</span> {!isArtifact(f.path) && <Count comments={comments} path={f.path} />}
          </button>
        ))}
      </nav>
      <section className="preview" aria-label="Preview">
        {selection && "artifact" in selection && <ArtifactPreview key={selection.artifact} item={item.id} artifact={selection.artifact} comments={current} open={isOpen} />}
        {change &&
          (change.patch === null ? (
            <p className="meta">This file is binary or too large to show.</p>
          ) : (
            <LineView key={change.path} lines={linesOfPatch(change.patch)} item={item.id} path={change.path} comments={current} open={isOpen && change.status !== "deleted"} />
          ))}
      </section>
      <Decision item={item} round={round} comments={comments} />
    </main>
  );
}

function Count({ comments, path }: { comments: Comment[]; path: string }) {
  const n = comments.filter((c) => c.path === path && c.state !== "resolved").length;
  return n > 0 ? (
    <span className="bubble" title={`${n} open comments`}>
      {n}
    </span>
  ) : null;
}

type View = "rendered" | "diff" | "raw";

function ArtifactPreview(props: { item: number; artifact: number; comments: Comment[]; open: boolean }) {
  const { data, error } = useArtifact(props.item, props.artifact);
  const [chosen, setView] = useState<View | null>(null);
  if (error) return <p className="error">{error.message}</p>;
  if (!data) return null;
  if (data.content === null) return <p className="meta">This file is binary or too large to show ({data.size} bytes).</p>;
  const isMarkdown = /\.(md|markdown)$/i.test(data.path);
  const view = chosen ?? (isMarkdown ? "rendered" : "raw");
  const views: [View, string][] = [["diff", data.patch_since ? `Diff to round ${data.patch_since}` : "Diff"], ["raw", "Raw"]];
  if (isMarkdown) views.unshift(["rendered", "Rendered"]);
  const common = { item: props.item, path: data.path, comments: props.comments, open: props.open };
  return (
    <>
      <div className="views" role="group" aria-label="View">
        {views.map(([v, label]) => (
          <button key={v} aria-pressed={view === v} onClick={() => setView(v)}>
            {label}
          </button>
        ))}
        {props.open && <span className="meta">{view === "rendered" ? "Click a paragraph to comment on it." : "Click a line number to comment on it."}</span>}
      </div>
      {view === "rendered" && <RenderedView text={data.content} {...common} />}
      {view === "raw" && <LineView lines={linesOfText(data.content)} {...common} />}
      {view === "diff" && (data.patch ? <LineView lines={linesOfPatch(data.patch)} {...common} /> : <p className="meta">This file did not change.</p>)}
    </>
  );
}

function Decision({ item, round, comments }: { item: ItemDetail; round: number; comments: Comment[] }) {
  const [comment, setComment] = useState("");
  const leave = () => (location.hash = `#/tasks/${item.task_id}`);
  const approve = useMutation({ mutationFn: () => api.approve(item.id), onSuccess: leave });
  const request = useMutation({ mutationFn: () => api.requestChanges(item.id, comment), onSuccess: leave });
  const pending = approve.isPending || request.isPending;
  const error = approve.error ?? request.error;
  const drafts = comments.filter((c) => c.state === "draft");
  const earlier = comments.filter((c) => c.state !== "draft");
  const isOpen = item.state === "awaiting_approval";
  return (
    <aside className="decision" aria-label="Decision">
      <div>
        <span className={`badge ${item.state}`}>{stateLabel[item.state]}</span>
        <h2>{item.title}</h2>
        <p className="meta">
          <a href={`#/items/${item.id}`}>#{item.id}</a> · <a href={`#/tasks/${item.task_id}`}>{stepOf(item) || "Task"}</a> · round {round}
        </p>
      </div>
      {isOpen && item.run?.needs_input_detail && <p className="detail reply">{item.run.needs_input_detail}</p>}
      {item.run?.result && <p className="summary">{item.run.result.summary}</p>}
      {item.criteria && (
        <div>
          <h3>Criteria</h3>
          <p className="summary">{item.criteria.trim()}</p>
        </div>
      )}
      {earlier.length > 0 && (
        <details open={earlier.some((c) => c.state === "sent")}>
          <summary>Earlier comments ({earlier.length})</summary>
          <div className="thread">
            {earlier.map((c) => (
              <CommentCard key={c.id} comment={c} showPlace />
            ))}
          </div>
        </details>
      )}
      <Questions item={item} open={isOpen} />
      {isOpen && (
        <section>
          <h3>Your review</h3>
          <div className="thread">
            {drafts.map((c) => (
              <CommentCard key={c.id} comment={c} showPlace />
            ))}
            <textarea aria-label="General comment" rows={3} placeholder="General comment for the agent" value={comment} onChange={(e) => setComment(e.target.value)} />
            {error && <p className="error">{error.message}</p>}
            <div className="actions">
              <button disabled={pending || (!comment.trim() && drafts.length === 0)} onClick={() => request.mutate()}>
                Request changes
              </button>
              <button
                className="primary"
                disabled={pending}
                onClick={() => (drafts.length === 0 || confirm(`Approve and do not send your ${drafts.length} draft comments?`)) && approve.mutate()}
              >
                Approve
              </button>
            </div>
          </div>
        </section>
      )}
    </aside>
  );
}

function Questions({ item, open }: { item: ItemDetail; open: boolean }) {
  const { data: questions } = useQuestions(item.id);
  const [body, setBody] = useState("");
  const ask = useMutation({ mutationFn: () => api.ask(item.id, body), onSuccess: () => setBody("") });
  const waiting = questions?.some((q) => q.state === "open") ?? false;
  const submit = (e: FormEvent) => {
    e.preventDefault();
    if (body.trim() && !ask.isPending && !waiting) ask.mutate();
  };
  if (!open && !questions?.length) return null;
  return (
    <section>
      <h3>Ask the agent</h3>
      <div className="thread">
        {questions?.map((q) => (
          <div key={q.id} className="comment">
            <strong className="summary">{q.body}</strong>
            {q.state === "answered" && <p className="summary">{q.answer}</p>}
            {q.state === "open" && !q.detail && <p className="meta">The agent works on the answer…</p>}
            {q.state === "open" && q.detail && <DialogKeys item={item.id} detail={q.detail} />}
            {q.state === "unanswered" && (
              <p className="meta">
                The agent wrote no answer. <a href={`#/items/${item.id}`}>Look at its terminal.</a>
              </p>
            )}
          </div>
        ))}
        {open && (
          <form onSubmit={submit}>
            <textarea aria-label="Question" rows={2} placeholder="Why did you …?" value={body} onChange={(e) => setBody(e.target.value)} />
            {ask.error && <p className="error">{ask.error.message}</p>}
            <button disabled={!body.trim() || waiting || ask.isPending}>Ask</button>
          </form>
        )}
      </div>
    </section>
  );
}

/** The agent shows a dialog before it answers. */
function DialogKeys({ item, detail }: { item: number; detail: string }) {
  const press = useMutation({ mutationFn: (key: string) => api.reply(item, { keys: [key] }) });
  const { data } = useTerminal(item, true, true);
  return (
    <>
      <p className="detail">{detail}</p>
      <pre className="terminal">{data?.content.trimEnd()}</pre>
      <div className="keys">
        {["1", "2", "3", "enter", "escape"].map((k) => (
          <button key={k} disabled={press.isPending} onClick={() => press.mutate(k)}>
            {k}
          </button>
        ))}
      </div>
      {press.error && <p className="error">{press.error.message}</p>}
    </>
  );
}
