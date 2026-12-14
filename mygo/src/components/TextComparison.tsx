import { useImperativeHandle, useLayoutEffect, useRef, type Ref } from "react";
import { defaultKeymap, history, historyKeymap } from "@codemirror/commands";
import { getChunks, MergeView } from "@codemirror/merge";
import { EditorState } from "@codemirror/state";
import { EditorView, keymap, lineNumbers } from "@codemirror/view";
import { LockKeyhole, Pencil } from "lucide-react";

export default function TextComparison({
  original,
  ref,
  onChanges,
}: {
  original: string;
  ref: Ref<{ read: () => string }>;
  onChanges: (count: number) => void;
}) {
  const container = useRef<HTMLDivElement>(null);
  const view = useRef<MergeView | null>(null);
  const baseline = useRef(original);

  useImperativeHandle(ref, () => ({
    read() {
      const text = view.current!.b.state.doc.toString();
      const newline = baseline.current.match(/\r\n?|\n/)?.[0];
      return newline && newline !== "\n" ? text.replaceAll("\n", newline) : text;
    },
  }), []);

  useLayoutEffect(() => {
    const common = [
      lineNumbers(),
      EditorView.lineWrapping,
      EditorView.updateListener.of(({ docChanged, state }) => {
        if (docChanged) onChanges(getChunks(state)?.chunks.length ?? 0);
      }),
    ];
    const merge = new MergeView({
      parent: container.current!,
      a: {
        doc: baseline.current,
        extensions: [
          common,
          EditorState.readOnly.of(true),
          EditorView.editable.of(false),
          EditorView.contentAttributes.of({ "aria-label": "原版（只读）", tabindex: "0" }),
        ],
      },
      b: {
        doc: baseline.current,
        extensions: [
          common,
          history(),
          keymap.of([...defaultKeymap, ...historyKeymap]),
          EditorView.contentAttributes.of({ "aria-label": "修改版" }),
        ],
      },
    });
    view.current = merge;
    return () => {
      merge.destroy();
      view.current = null;
    };
  }, [onChanges]);

  // Advance only the baseline on save, preserving undo history and any newer edits.
  useLayoutEffect(() => {
    if (original === baseline.current) return;
    const left = view.current!.a;
    baseline.current = original;
    left.dispatch({ changes: { from: 0, to: left.state.doc.length, insert: original } });
  }, [original]);

  return (
    <div className="text-comparison">
      <div className="comparison-head">
        <div><LockKeyhole size={14} />原版<span>只读</span></div>
        <div><Pencil size={14} />修改版<span>可编辑</span></div>
      </div>
      <div className="comparison-content" ref={container} />
    </div>
  );
}
