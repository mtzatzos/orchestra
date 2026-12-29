import { Fragment, type KeyboardEvent, type PointerEvent, type ReactNode, useRef, useState } from "react";

const min = 160;
const minMain = 280; // also in styles.css

export interface Pane {
  id: string;
  label: string;
  /** The first width in pixels. */
  width: number;
  content: ReactNode;
  /** The number of things in the pane that wait for the user. */
  waiting?: number;
}

interface Layout {
  widths: Record<string, number>;
  hidden: string[];
}

/**
 * A main area with panes on its left and right side. The user shows and hides
 * each pane, and drags the borders or moves them with the arrow keys. The
 * browser keeps the layout under this name. A hidden pane keeps its state.
 */
export function Panes({ name, left, main, right }: { name: string; left: Pane[]; main: ReactNode; right: Pane[] }) {
  const mainArea = useRef<HTMLDivElement>(null);
  const [layout, setLayout] = useState<Layout>(() => ({ widths: {}, hidden: [], ...JSON.parse(localStorage.getItem(`panes.${name}`) ?? "{}") }));
  const save = (next: Layout) => {
    setLayout(next);
    localStorage.setItem(`panes.${name}`, JSON.stringify(next));
  };
  const toggle = (id: string) => save({ ...layout, hidden: layout.hidden.includes(id) ? layout.hidden.filter((h) => h !== id) : [...layout.hidden, id] });

  const show = (pane: Pane, side: "left" | "right") => {
    const hidden = layout.hidden.includes(pane.id);
    const width = layout.widths[pane.id] ?? pane.width;
    // The pane is on the outer side of its handle.
    const boxOf = (handle: Element) => (side === "left" ? handle.previousElementSibling! : handle.nextElementSibling!).getBoundingClientRect();
    const resize = (handle: Element, to: number) => {
      const free = mainArea.current!.getBoundingClientRect().width - minMain;
      const next = Math.round(Math.max(min, Math.min(to, boxOf(handle).width + free)));
      save({ ...layout, widths: { ...layout.widths, [pane.id]: next } });
    };
    const area = (
      <div className="pane" style={{ flexBasis: width }} hidden={hidden} role="region" aria-label={pane.label}>
        {pane.content}
      </div>
    );
    const handle = !hidden && (
      <div
        className="handle"
        role="separator"
        aria-orientation="vertical"
        aria-label={`Width of ${pane.label}`}
        aria-valuenow={width}
        aria-valuemin={min}
        tabIndex={0}
        title="Drag to resize. Double click to reset."
        onPointerDown={(e: PointerEvent) => {
          if (e.button === 0) e.currentTarget.setPointerCapture(e.pointerId);
        }}
        onPointerMove={(e: PointerEvent) => {
          if (!e.currentTarget.hasPointerCapture(e.pointerId)) return;
          const box = boxOf(e.currentTarget);
          resize(e.currentTarget, side === "left" ? e.clientX - box.left : box.right - e.clientX);
        }}
        onDoubleClick={(e) => resize(e.currentTarget, pane.width)}
        onKeyDown={(e: KeyboardEvent) => {
          const step = { ArrowLeft: -20, ArrowRight: 20 }[e.key];
          if (!step) return;
          e.preventDefault();
          resize(e.currentTarget, boxOf(e.currentTarget).width + (side === "left" ? step : -step));
        }}
      />
    );
    return (
      <Fragment key={pane.id}>
        {side === "right" && handle}
        {area}
        {side === "left" && handle}
      </Fragment>
    );
  };

  return (
    <>
      <div className="pane-bar" role="group" aria-label="Show or hide">
        {[...left, ...right].map((p) => (
          <button key={p.id} aria-pressed={!layout.hidden.includes(p.id)} title={layout.hidden.includes(p.id) ? `Show ${p.label}` : `Hide ${p.label}`} onClick={() => toggle(p.id)}>
            {p.label} {!!p.waiting && <span className="bubble">{p.waiting}</span>}
          </button>
        ))}
      </div>
      <main className="panes">
        {left.map((p) => show(p, "left"))}
        <div ref={mainArea} className="pane main">
          {main}
        </div>
        {right.map((p) => show(p, "right"))}
      </main>
    </>
  );
}
