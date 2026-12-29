import { useMutation } from "@tanstack/react-query";
import { createContext, type FormEvent, Fragment, type MouseEvent, type ReactNode, useContext, useState } from "react";
import Markdown, { type Components, type ExtraProps } from "react-markdown";
import remarkGfm from "remark-gfm";
import { api, type Comment, type NewComment } from "./api";
import { threads } from "./threads";

export interface Range {
  start: number;
  end: number;
}

/** One line on the screen. Only a line of the new version has a number to comment on. */
export interface Line {
  kind: "same" | "added" | "removed" | "hunk";
  number: number;
  text: string;
}

export function linesOfText(text: string): Line[] {
  return text
    .replace(/\n$/, "")
    .split("\n")
    .map((t, i) => ({ kind: "same", number: i + 1, text: t }));
}

/** Reads a unified diff. The lines before the first hunk have no information. */
export function linesOfPatch(patch: string): Line[] {
  const out: Line[] = [];
  let next = 0;
  for (const text of patch.replace(/\n$/, "").split("\n")) {
    const hunk = /^@@ -\d+(?:,\d+)? \+(\d+)/.exec(text);
    if (hunk) {
      next = Number(hunk[1]);
      out.push({ kind: "hunk", number: 0, text });
    } else if (out.length === 0 || text.startsWith("\\")) {
      continue;
    } else if (text.startsWith("-")) {
      out.push({ kind: "removed", number: 0, text: text.slice(1) });
    } else {
      out.push({ kind: text.startsWith("+") ? "added" : "same", number: next++, text: text.slice(1) });
    }
  }
  return out;
}

interface CommentProps {
  item: number;
  path: string;
  comments: Comment[];
  /** False when the round does not wait for a decision. */
  open: boolean;
}

/** Lines with numbers. A click on a number starts a comment, and shift makes a range. */
export function LineView({ lines, ...props }: CommentProps & { lines: Line[] }) {
  const [range, setRange] = useState<Range | null>(null);
  const known = new Set(lines.map((l) => l.number));
  const select = (n: number, extend: boolean) => {
    if (!extend || !range) return setRange({ start: n, end: n });
    const next = { start: Math.min(range.start, n), end: Math.max(range.end, n) };
    // A diff does not show all the lines, and a comment needs all of its lines.
    for (let i = next.start; i <= next.end; i++) if (!known.has(i)) return setRange({ start: n, end: n });
    setRange(next);
  };
  return (
    <div className="lines" role="table" aria-label={props.path}>
      {lines.map((l, i) => (
        <Fragment key={i}>
          <div className={`line ${l.kind}${range && l.number >= range.start && l.number <= range.end ? " selected" : ""}`} role="row">
            {l.number > 0 && props.open ? (
              <button className="number" title="Comment on this line. Hold shift for more lines." aria-label={`Comment on line ${l.number}`} onClick={(e) => select(l.number, e.shiftKey)}>
                {l.number}
              </button>
            ) : (
              <span className="number">{l.number || ""}</span>
            )}
            <span className="sign">{{ added: "+", removed: "−", same: "", hunk: "" }[l.kind]}</span>
            <code>{l.text || " "}</code>
          </div>
          {l.number > 0 && <CommentsAt line={l.number} range={range} onClose={() => setRange(null)} {...props} />}
        </Fragment>
      ))}
    </div>
  );
}

/** The comments that end at a line, and the form when the selection ends there. */
function CommentsAt({ line, range, onClose, ...props }: CommentProps & { line: number; range: Range | null; onClose: () => void }) {
  const here = props.comments.filter((c) => c.path === props.path && c.line_end === line);
  const form = range?.end === line;
  if (here.length === 0 && !form) return null;
  return (
    <div className="thread">
      {here.map((c) => (
        <CommentCard key={c.id} comment={c} />
      ))}
      {form && <CommentForm item={props.item} at={{ path: props.path, line_start: range.start, line_end: range.end }} onClose={onClose} />}
    </div>
  );
}

/** Shows the comments of a line at the place that the plugin "threads" found. */
const ThreadOfLine = createContext<(line: number) => ReactNode>(() => null);

const components = {
  a: ({ node: _, ...props }) => <a {...props} target="_blank" rel="noreferrer" />,
  "comment-thread": ({ node }: ExtraProps) => useContext(ThreadOfLine)(Number(node?.properties.dataLine)),
} as Components;

/** A Markdown text of an agent, without comments. */
export function Page({ text }: { text: string }) {
  return (
    <div className="markdown">
      <Markdown remarkPlugins={[remarkGfm]} components={components}>
        {text}
      </Markdown>
    </div>
  );
}

/** Markdown as a page. A click on a block starts a comment. HTML in the source is shown as text. */
export function RenderedView({ text, ...props }: CommentProps & { text: string }) {
  const [range, setRange] = useState<Range | null>(null);
  const onClick = (e: MouseEvent) => {
    const target = e.target as HTMLElement;
    if (!props.open || target.closest("a, .thread") || getSelection()?.toString()) return;
    const block = target.closest<HTMLElement>("[data-start]");
    if (block) setRange({ start: Number(block.dataset.start), end: Number(block.dataset.end) });
  };
  const lines = props.comments.filter((c) => c.path === props.path && c.line_end > 0).map((c) => c.line_end);
  if (range) lines.push(range.end);
  return (
    <ThreadOfLine value={(line) => <CommentsAt key={line} line={line} range={range} onClose={() => setRange(null)} {...props} />}>
      <article className={props.open ? "markdown commentable" : "markdown"} onClick={onClick}>
        <Markdown remarkPlugins={[remarkGfm]} rehypePlugins={[[threads, { lines, selected: range }]]} components={components}>
          {text}
        </Markdown>
      </article>
    </ThreadOfLine>
  );
}

const place = (c: { path: string; line_start: number; line_end: number; quote?: string }) => {
  if (!c.path) return c.quote ? "Answer" : "General";
  if (!c.line_start) return c.path;
  return `${c.path}, ${c.line_start === c.line_end ? `line ${c.line_start}` : `lines ${c.line_start} to ${c.line_end}`}`;
};

function CommentForm({ item, at, onClose }: { item: number; at: Omit<NewComment, "body">; onClose: () => void }) {
  const [body, setBody] = useState("");
  const add = useMutation({ mutationFn: () => api.addComment(item, { ...at, body }), onSuccess: onClose });
  const submit = (e: FormEvent) => {
    e.preventDefault();
    if (body.trim() && !add.isPending) add.mutate();
  };
  return (
    <form className="comment" onSubmit={submit}>
      <span className="meta">{place(at)}</span>
      <textarea
        aria-label="Comment"
        autoFocus
        rows={3}
        value={body}
        onChange={(e) => setBody(e.target.value)}
        onKeyDown={(e) => {
          if (e.key === "Escape") onClose();
          if (e.key === "Enter" && (e.metaKey || e.ctrlKey)) submit(e);
        }}
      />
      {add.error && <p className="error">{add.error.message}</p>}
      <div className="actions">
        <button className="primary" disabled={!body.trim() || add.isPending}>
          Add comment
        </button>
        <button type="button" onClick={onClose}>
          Discard
        </button>
      </div>
    </form>
  );
}

const progressLabel = { addressed: "Lines changed", unchanged: "Lines did not change", outdated: "File is gone" };

/** A comment with its actions: a draft can be changed, a sent one can be resolved. */
export function CommentCard({ comment, showPlace }: { comment: Comment; showPlace?: boolean }) {
  const [draft, setDraft] = useState<string | null>(null);
  const edit = useMutation({ mutationFn: (body: string) => api.editComment(comment.id, body), onSuccess: () => setDraft(null) });
  const remove = useMutation({ mutationFn: () => api.deleteComment(comment.id) });
  const resolve = useMutation({ mutationFn: () => api.resolveComment(comment.id) });
  const error = edit.error ?? remove.error ?? resolve.error;
  return (
    <div className={`comment ${comment.state}`}>
      <span className="meta">
        {showPlace && `${place(comment)} · `}
        {comment.author === "conductor" && "Conductor · "}
        {comment.state === "draft" ? "Draft" : `Round ${comment.round}`}
        {comment.state === "resolved" && " · Resolved"}
        {comment.progress && comment.state !== "resolved" && <strong className={comment.progress}> · {progressLabel[comment.progress]}</strong>}
      </span>
      {showPlace && comment.quote && <pre className="quote">{comment.quote}</pre>}
      {draft === null ? <p className="summary">{comment.body}</p> : <textarea aria-label="Comment" rows={3} value={draft} onChange={(e) => setDraft(e.target.value)} />}
      {error && <p className="error">{error.message}</p>}
      {comment.state !== "resolved" && (
        <div className="actions">
          {comment.state === "sent" && <button onClick={() => resolve.mutate()}>Resolve</button>}
          {comment.state === "draft" && draft === null && <button onClick={() => setDraft(comment.body)}>Edit</button>}
          {comment.state === "draft" && draft === null && <button onClick={() => remove.mutate()}>Delete</button>}
          {draft !== null && (
            <button className="primary" disabled={!draft.trim()} onClick={() => edit.mutate(draft)}>
              Save
            </button>
          )}
        </div>
      )}
    </div>
  );
}
