import type { ExtraProps } from "react-markdown";

type Element = NonNullable<ExtraProps["node"]>;
type Parent = { children: (Element | { type: string })[] };

const commentable = new Set(["p", "h1", "h2", "h3", "h4", "h5", "h6", "li", "pre", "blockquote", "table", "tr"]);

const isElement = (n: { type: string }): n is Element => n.type === "element";
const isList = (n: { type: string }) => isElement(n) && (n.tagName === "ul" || n.tagName === "ol");
const element = (tagName: string, properties: Element["properties"], children: Element[] = []): Element => ({ type: "element", tagName, properties, children });

/**
 * A rehype plugin that connects a page to the lines of its Markdown source.
 * Each block gets data-start and data-end. After the block that contains one of
 * the given lines comes an element "comment-thread" with data-line. The blocks
 * of the selection get the class "selected".
 */
export function threads({ lines, selected }: { lines: number[]; selected: { start: number; end: number } | null }) {
  return (tree: Parent) => {
    const blocks: { node: Element; parent: Parent; start: number; end: number }[] = [];
    const visit = (parent: Parent) => {
      for (const node of parent.children) {
        if (!isElement(node)) continue;
        if (node.position && commentable.has(node.tagName)) {
          const start = node.position.start.line;
          // The nested lists of an entry have entries of their own.
          const nested = node.tagName === "li" ? node.children.find(isList) : undefined;
          const end = nested?.position ? Math.max(start, nested.position.start.line - 1) : node.position.end.line;
          blocks.push({ node, parent, start, end });
          node.properties.dataStart = start;
          node.properties.dataEnd = end;
          if (selected?.start === start && selected.end === end) node.properties.className = ["selected"];
        }
        visit(node);
      }
    };
    visit(tree);
    // From the last line to the first, because each thread goes directly after its block.
    for (const line of [...new Set(lines)].sort((a, b) => b - a)) {
      const thread = element("comment-thread", { dataLine: line });
      // The last match is the innermost one. A line between two blocks belongs to the one before it.
      const block = blocks.findLast((b) => b.start <= line && line <= b.end) ?? blocks.findLast((b) => b.start <= line);
      if (!block) {
        tree.children.unshift(thread);
      } else if (block.node.tagName === "li") {
        const list = block.node.children.findIndex(isList);
        block.node.children.splice(list < 0 ? block.node.children.length : list, 0, thread);
      } else {
        const inTable = block.node.tagName === "tr";
        block.parent.children.splice(block.parent.children.indexOf(block.node) + 1, 0, inTable ? element("tr", {}, [element("td", { colSpan: 1000 }, [thread])]) : thread);
      }
    }
  };
}
