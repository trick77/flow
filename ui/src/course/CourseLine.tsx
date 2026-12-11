import { useTranslation } from "react-i18next";

import type { Course } from "../api/types.gen";
import { doneCount, problem } from "./model";
import "./course.css";

// CourseLine is the course in a sidebar row, in place of the branch: a bar
// per step and the step that wants a look, or how many are stamped.
export function CourseLine({ course }: { course: Course }) {
  const { t } = useTranslation("course");
  const p = problem(course);
  const text = p
    ? `${t(`step.${p.id}`)}: ${t(`state.${p.state}`).toLowerCase()}`
    : t("stamped", { done: doneCount(course), total: course.steps.length });
  return (
    <span className="cs-line">
      <span className="cs-minis" aria-hidden="true">
        {course.steps.map((s) => (
          <i key={s.id} className={s.state} />
        ))}
      </span>
      <span className={p ? "c-" + p.state : "c-done"}>{text}</span>
    </span>
  );
}
