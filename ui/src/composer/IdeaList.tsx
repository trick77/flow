import {
  useCallback,
  useEffect,
  useRef,
  useState,
  type KeyboardEvent,
} from "react";
import { useTranslation } from "react-i18next";
import { deleteIdea, errorCode, listIdeas, updateIdea } from "../api";
import type { Idea, IdeaUpdate } from "../api/types.gen";
import { formatDate, formatNumber } from "../i18n/format";
import { clear, showFailure, useOwnedSlots } from "../notify";
import { Icon } from "../shell/Icon";
import { isComposingKey } from "../shell/composingKey";

export interface Ideas {
  // The project's ideas, newest first; empty until its list has answered.
  list: readonly Idea[];
  // add puts an idea just kept at the top.
  add: (idea: Idea) => void;
  // put replaces an idea by its changed self; drop takes one out.
  put: (idea: Idea) => void;
  drop: (idea: Idea) => void;
}

// useIdeas holds a project's ideas for the list under the new session's
// box. They are read whenever the view shows again (active) or its project
// changes: an idea kept in a session meanwhile is there. A failed read
// leaves the list as it was; it is an extra, not what the view is for.
export function useIdeas(
  projectId: string | undefined,
  active: boolean,
): Ideas {
  const [state, setState] = useState<{ projectId: string; list: Idea[] }>();
  // Counts the changes made here, per project: a read that began before one
  // would bring back a deleted idea or an old text, so its answer is dropped
  // and the list is read once more.
  const changes = useRef(new Map<string, number>());
  const [again, setAgain] = useState(0);
  // Counts the re-reads asked for. A read answering before its effect was
  // cleaned up (the cleanup runs after the render) is not stale yet: it must
  // see that a newer read is already coming and not ask for one more.
  const asks = useRef(0);
  const askAgain = useCallback(() => {
    asks.current += 1;
    setAgain((n) => n + 1);
  }, []);
  // The project whose list is held.
  const held = useRef<string | undefined>(undefined);
  useEffect(() => {
    if (projectId === undefined || !active) return;
    let stale = false;
    const mine = asks.current;
    const before = changes.current.get(projectId) ?? 0;
    listIdeas(projectId).then(
      (list) => {
        if (stale || asks.current !== mine) return;
        if ((changes.current.get(projectId) ?? 0) !== before) {
          askAgain();
          return;
        }
        held.current = projectId;
        setState({ projectId, list });
      },
      () => {},
    );
    return () => {
      stale = true;
    };
  }, [projectId, active, again, askAgain]);

  // A change applies to the list it was made on only: after a switch of the
  // project the answer of the old one's request touches nothing. Without
  // that project's list (its read failed, or has not answered) there is
  // nothing to apply it to: the list is read, and holds the change.
  const change = useCallback(
    (of: string, next: (list: Idea[]) => Idea[]) => {
      changes.current.set(of, (changes.current.get(of) ?? 0) + 1);
      if (held.current !== of) askAgain();
      setState((s) =>
        s !== undefined && s.projectId === of
          ? { projectId: of, list: next(s.list) }
          : s,
      );
    },
    [askAgain],
  );
  const add = useCallback(
    (idea: Idea) =>
      change(idea.projectId, (list) => [
        idea,
        ...list.filter((i) => i.id !== idea.id),
      ]),
    [change],
  );
  const put = useCallback(
    (idea: Idea) =>
      change(idea.projectId, (list) =>
        list.map((i) => (i.id === idea.id ? idea : i)),
      ),
    [change],
  );
  const drop = useCallback(
    (idea: Idea) =>
      change(idea.projectId, (list) => list.filter((i) => i.id !== idea.id)),
    [change],
  );
  const list =
    state !== undefined && state.projectId === projectId ? state.list : none;
  return { list, add, put, drop };
}

const none: readonly Idea[] = [];

const SLOT = "ideas";

// IdeaList is a project's ideas under the new session's box: the open ones
// with the day they were kept, the done ones folded away below. A click on
// an idea, or its button, hands its text to the box (onUse). spec: the box
// starts a spec session, the button and the hint say so.
export function IdeaList({
  project,
  ideas,
  disabled = false,
  spec = false,
  onUse,
}: {
  project: string;
  ideas: Ideas;
  // A start runs: nothing is taken meanwhile.
  disabled?: boolean;
  spec?: boolean;
  onUse: (text: string) => void;
}) {
  const { t } = useTranslation("composer");
  const [doneOpen, setDoneOpen] = useState(false);
  // The idea edited; focus: the owner opened it (not a failed save).
  const [editing, setEditing] = useState<{
    id: string;
    focus: boolean;
  } | null>(null);
  // The ideas a request runs for: their buttons wait.
  const [busy, setBusy] = useState<readonly string[]>([]);
  useOwnedSlots(SLOT);

  // The new texts whose save failed, by idea: the edit opens on them.
  const [unsaved, setUnsaved] = useState<ReadonlyMap<string, string>>(
    () => new Map(),
  );
  const keep = (id: string, text: string | null) =>
    setUnsaved((m) => {
      const next = new Map(m);
      if (text === null) next.delete(id);
      else next.set(id, text);
      return next;
    });

  const run = (
    idea: Idea,
    call: Promise<Idea | void>,
    onFailed?: () => void,
  ) => {
    clear(SLOT);
    setBusy((b) => [...b, idea.id]);
    call
      .then((next) => {
        if (next) ideas.put(next);
        else ideas.drop(idea);
      })
      .catch((err: unknown) => {
        const code = errorCode(err);
        // Gone already (deleted in another tab): it leaves the list too.
        if (code === "not_found") ideas.drop(idea);
        else onFailed?.();
        showFailure(SLOT, { code });
      })
      .finally(() => setBusy((b) => b.filter((id) => id !== idea.id)));
  };
  const update = (idea: Idea, change: IdeaUpdate) =>
    run(idea, updateIdea(idea.id, change));
  // A failed save opens the field again on the new text, unless the owner
  // edits another idea by now.
  const saveText = (idea: Idea, text: string) =>
    run(idea, updateIdea(idea.id, { text }), () => {
      keep(idea.id, text);
      setEditing((e) => e ?? { id: idea.id, focus: false });
    });

  if (ideas.list.length === 0) return null;
  const open = ideas.list.filter((i) => i.doneAt === undefined);
  const done = ideas.list.filter((i) => i.doneAt !== undefined);

  const row = (idea: Idea) => {
    const isDone = idea.doneAt !== undefined;
    const waits = disabled || busy.includes(idea.id);
    return (
      <li key={idea.id} className={isDone ? "idea-row done" : "idea-row"}>
        <span className="idea-main">
          {editing?.id === idea.id ? (
            <IdeaEdit
              text={unsaved.get(idea.id) ?? idea.text}
              // Opened by itself after a failure: the focus stays where it is.
              focus={editing.focus}
              onDone={(text) => {
                setEditing(null);
                keep(idea.id, null);
                if (text !== null && text !== idea.text) saveText(idea, text);
              }}
            />
          ) : isDone ? (
            <span className="idea-text">{idea.text}</span>
          ) : (
            <button
              type="button"
              className="idea-text"
              title={t("ideaUse")}
              aria-description={t("ideaUse")}
              disabled={disabled}
              onClick={() => onUse(idea.text)}
            >
              {idea.text}
            </button>
          )}
          <time className="idea-when" dateTime={idea.createdAt}>
            {formatDate(new Date(idea.createdAt))}
          </time>
        </span>
        {editing?.id !== idea.id && (
          <span className="idea-end">
            <span className="idea-acts">
              {isDone ? (
                <Act
                  icon="reload"
                  label={t("ideaReopen")}
                  disabled={waits}
                  onClick={() => update(idea, { done: false })}
                />
              ) : (
                <>
                  <Act
                    icon="check"
                    label={t("ideaDone")}
                    disabled={waits}
                    onClick={() => update(idea, { done: true })}
                  />
                  <Act
                    icon="edit"
                    label={t("ideaEdit")}
                    disabled={waits}
                    onClick={() => setEditing({ id: idea.id, focus: true })}
                  />
                </>
              )}
              <Act
                icon="trash"
                label={t("ideaDelete")}
                disabled={waits}
                onClick={() => run(idea, deleteIdea(idea.id))}
              />
            </span>
            {/* Always shown, unlike the actions: the explicit way to take
                an idea, the text's click being easy to miss. */}
            {!isDone && (
              <button
                type="button"
                className="btn sm idea-take"
                disabled={disabled}
                onClick={() => onUse(idea.text)}
              >
                {t(spec ? "ideaTakeSpec" : "ideaTake")}
              </button>
            )}
          </span>
        )}
      </li>
    );
  };

  return (
    <section className="ideas" aria-label={t("ideasOf", { project })}>
      <h3 className="ideas-h">
        <span className="ideas-badge" aria-hidden="true">
          <Icon name="bulb" />
        </span>
        <span>{t("ideasOf", { project })}</span>
        <span className="ideas-n">{formatNumber(open.length)}</span>
        {open.length > 0 && (
          <span className="ideas-hint">
            {t(spec ? "ideasHintSpec" : "ideasHint")}
          </span>
        )}
      </h3>
      {open.length > 0 && <ul className="idea-list">{open.map(row)}</ul>}
      {done.length > 0 && (
        <>
          <button
            type="button"
            className="idea-fold"
            aria-expanded={doneOpen}
            onClick={() => setDoneOpen((o) => !o)}
          >
            <Icon name={doneOpen ? "chevDown" : "chevRight"} />
            <span>{t("ideasDone")}</span>
            <span>{formatNumber(done.length)}</span>
          </button>
          {doneOpen && <ul className="idea-list">{done.map(row)}</ul>}
        </>
      )}
    </section>
  );
}

function Act({
  icon,
  label,
  disabled,
  onClick,
}: {
  icon: "check" | "edit" | "trash" | "reload";
  label: string;
  disabled: boolean;
  onClick: () => void;
}) {
  return (
    <button
      type="button"
      className="icon-btn"
      aria-label={label}
      title={label}
      disabled={disabled}
      onClick={onClick}
    >
      <Icon name={icon} />
    </button>
  );
}

// IdeaEdit is an idea's text as a field: Enter or leaving it saves, Escape
// keeps the old text, Shift+Enter breaks the line (an idea may have several).
// onDone gets the new text, null for none.
function IdeaEdit({
  text,
  focus,
  onDone,
}: {
  text: string;
  focus: boolean;
  onDone: (text: string | null) => void;
}) {
  const { t } = useTranslation("composer");
  const [draft, setDraft] = useState(text);
  // Only the first finish counts: a blur may still reach the field after
  // Enter or Escape, before it is gone.
  const ended = useRef(false);
  const done = (save: boolean) => {
    if (ended.current) return;
    ended.current = true;
    const next = draft.trim();
    onDone(save && next !== "" ? next : null);
  };
  const onKeyDown = (e: KeyboardEvent<HTMLTextAreaElement>) => {
    if (e.key === "Enter" && !e.shiftKey && !isComposingKey(e)) {
      e.preventDefault();
      done(true);
    } else if (e.key === "Escape") {
      e.preventDefault();
      e.stopPropagation();
      done(false);
    }
  };
  return (
    <textarea
      className="idea-edit"
      aria-label={t("ideaEditLabel")}
      rows={1}
      value={draft}
      maxLength={2000}
      autoFocus={focus}
      onFocus={(e) => e.currentTarget.select()}
      onChange={(e) => setDraft(e.target.value)}
      onKeyDown={onKeyDown}
      onBlur={() => done(true)}
    />
  );
}
