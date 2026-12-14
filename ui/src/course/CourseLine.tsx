import { useTranslation } from "react-i18next";

import type { Course } from "../api/types.gen";
import { betweenKey, doneCount, problem, repoName, stepKey } from "./model";
import "./course.css";

// CourseLine is the course in a sidebar row, in place of the branch: a bar
// per step and the step that wants a look, or how many are stamped. With
// several repositories the step names its repository. Live (a session not
// archived), the step it stands in pulses: an archived course may still hold
// a running stamp, which must not. Between two stamps, while the session's
// own turn runs (turn; live alone also counts children and background tasks),
// the step in work pulses in its own colour (betweenKey).
export function CourseLine({
  course,
  live = false,
  turn = false,
}: {
  course: Course;
  live?: boolean;
  turn?: boolean;
}) {
  const { t } = useTranslation("course");
  const p = problem(course);
  const between = live && turn ? betweenKey(course) : undefined;
  let text: string = t("stamped", {
    done: doneCount(course),
    total: course.steps.length,
  });
  if (p) {
    const step: string = t(`step.${p.id}`);
    const name =
      p.repo !== undefined
        ? t("st.inRepo", { name: step, repo: repoName(p.repo) })
        : step;
    text = `${name}: ${t(`state.${p.state}`).toLowerCase()}`;
  }
  return (
    <span className="cs-line">
      <span className={"cs-minis" + (live ? " live" : "")} aria-hidden="true">
        {course.steps.map((s) => (
          <i
            key={stepKey(s)}
            className={s.state + (stepKey(s) === between ? " orch" : "")}
          />
        ))}
      </span>
      <span className={p ? "c-" + p.state : "c-done"}>{text}</span>
    </span>
  );
}
