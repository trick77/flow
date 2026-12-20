import { useId, type KeyboardEvent, type ReactNode } from "react";
import { useTranslation } from "react-i18next";

// The kind diagrams: the two ways from a message to shipped (order),
// inside a spec session (spec), and on an orchestrated build's floor (orch).
// Every box is a toggle button; the parent holds the selection and the
// detail area the boxes control. Geometry is fixed to the texts' widths.

export type KindTab = "order" | "spec" | "orch";

export const KIND_TABS: readonly KindTab[] = ["order", "spec", "orch"];

export const KIND_NODES: Record<KindTab, readonly string[]> = {
  order: [
    "message",
    "planning",
    "readyspec",
    "onemodel",
    "workshop",
    "inspection",
    "shipping",
    "shipped",
  ],
  spec: ["mock", "mockreview", "plan", "plancheck", "readyspec"],
  orch: [
    "readyspec",
    "breakdown",
    "brief",
    "build",
    "check",
    "review",
    "fixes",
    "acceptance",
    "gate",
    "ship",
  ],
};

type KindDiagramProps = {
  tab: KindTab;
  selected: string | null;
  onSelect: (node: string) => void;
  detailId: string;
};

export function KindDiagram(props: KindDiagramProps) {
  return (
    <div className="kdiagram">
      {props.tab === "order" && <OrderDiagram {...props} />}
      {props.tab === "spec" && <SpecDiagram {...props} />}
      {props.tab === "orch" && <OrchDiagram {...props} />}
    </div>
  );
}

// Way is one of the two ways to build, each in a colour of its own; a line
// without one belongs to neither alone.
type Way = "one" | "orch";

type Ids = {
  title: string;
  desc: string;
  head: string;
  headOne: string;
  headOrch: string;
};

// useSvgIds: ids unique per instance, without the colons useId puts in,
// so url(#…) references resolve.
function useSvgIds(): Ids {
  const base = "kd" + useId().replace(/[^A-Za-z0-9_-]/g, "");
  return {
    title: `${base}-title`,
    desc: `${base}-desc`,
    head: `${base}-head`,
    headOne: `${base}-head-one`,
    headOrch: `${base}-head-orch`,
  };
}

// Frame: the svg with its name, description, arrowheads and background.
function Frame(props: {
  ids: Ids;
  height: number;
  title: string;
  desc: string;
  children: ReactNode;
}) {
  const { ids } = props;
  return (
    <svg
      viewBox={`0 0 880 ${props.height}`}
      xmlns="http://www.w3.org/2000/svg"
      role="group"
      aria-labelledby={`${ids.title} ${ids.desc}`}
    >
      <title id={ids.title}>{props.title}</title>
      <desc id={ids.desc}>{props.desc}</desc>
      <defs>
        <marker
          id={ids.head}
          markerWidth="8"
          markerHeight="6"
          refX="7"
          refY="3"
          orient="auto"
        >
          <polygon className="kd-head" points="0 0, 8 3, 0 6" />
        </marker>
        <marker
          id={ids.headOne}
          markerWidth="8"
          markerHeight="6"
          refX="7"
          refY="3"
          orient="auto"
        >
          <polygon className="kd-head-one" points="0 0, 8 3, 0 6" />
        </marker>
        <marker
          id={ids.headOrch}
          markerWidth="8"
          markerHeight="6"
          refX="7"
          refY="3"
          orient="auto"
        >
          <polygon className="kd-head-orch" points="0 0, 8 3, 0 6" />
        </marker>
      </defs>
      <rect className="kd-bg" width="100%" height="100%" />
      {props.children}
    </svg>
  );
}

type Geo = { x: number; y: number; width: number; height: number; rx: number };

type NodeCtx = Omit<KindDiagramProps, "tab">;

// Node: one box as a toggle button, with its focus ring, an opaque
// underlay (the tinted fill must not let lines show through) and the box.
function Node(props: {
  ctx: NodeCtx;
  node: string;
  label: string;
  ring: Geo;
  box: Geo;
  look: "term" | "step" | "focal" | "opt";
  children: ReactNode;
}) {
  const { ctx, node } = props;
  const onKeyDown = (e: KeyboardEvent<SVGGElement>) => {
    if (e.key === "Enter" || e.key === " ") {
      e.preventDefault();
      ctx.onSelect(node);
    }
  };
  return (
    <g
      className="knode"
      role="button"
      tabIndex={0}
      aria-pressed={ctx.selected === node}
      aria-controls={ctx.detailId}
      aria-label={props.label}
      data-node={node}
      onClick={() => ctx.onSelect(node)}
      onKeyDown={onKeyDown}
    >
      <rect className="kring" {...props.ring} />
      <rect className="kd-bg" {...props.box} />
      <rect className={`kbox kd-${props.look}`} {...props.box} />
      {props.children}
    </g>
  );
}

// Mark: a station's small framed mark in a box's corner.
function Mark(props: { x: number; y: number; width: number; text: string }) {
  return (
    <>
      <rect
        className="kd-markbox"
        x={props.x}
        y={props.y}
        width={props.width}
        height="12"
        rx="2"
      />
      <text className="kd-mark" x={props.x + props.width / 2} y={props.y + 9}>
        {props.text}
      </text>
    </>
  );
}

function Label(props: { x: number; y: number; text: string }) {
  return (
    <text className="kd-label" x={props.x} y={props.y}>
      {props.text}
    </text>
  );
}

function Sub(props: { x: number; y: number; text: string; dim?: boolean }) {
  return (
    <text
      className={props.dim ? "kd-sub kd-sub-dim" : "kd-sub"}
      x={props.x}
      y={props.y}
    >
      {props.text}
    </text>
  );
}

// Tag: an arrow's label on an opaque mask.
function Tag(props: {
  x: number;
  y: number;
  width: number;
  text: string;
  way?: Way;
}) {
  return (
    <>
      <rect
        className="kd-bg"
        x={props.x}
        y={props.y}
        width={props.width}
        height="12"
        rx="2"
      />
      <text
        className={props.way ? `kd-tag kd-tag-${props.way}` : "kd-tag"}
        x={props.x + props.width / 2}
        y={props.y + 9}
      >
        {props.text}
      </text>
    </>
  );
}

function OrderDiagram({ selected, onSelect, detailId }: KindDiagramProps) {
  const { t } = useTranslation("composer");
  const { t: tc } = useTranslation("course");
  const ids = useSvgIds();
  const ctx = { selected, onSelect, detailId };
  const head = `url(#${ids.head})`;
  const headOne = `url(#${ids.headOne})`;
  const headOrch = `url(#${ids.headOrch})`;
  const station = t("kindDiaOrderStation");
  return (
    <Frame
      ids={ids}
      height={288}
      title={t("kindDiaOrderTitle")}
      desc={t("kindDiaOrderDesc")}
    >
      <line
        className="kd-line"
        x1="88"
        y1="72"
        x2="88"
        y2="112"
        markerEnd={head}
      />
      <line
        className="kd-line kd-line-one"
        x1="148"
        y1="40"
        x2="408"
        y2="40"
        markerEnd={headOne}
      />
      <path
        className="kd-line kd-line-one"
        d="M240 112 V72 A8 8 0 0 1 248 64 H408"
        markerEnd={headOne}
      />
      <path
        className="kd-line kd-line-one"
        d="M664 48 H812 A8 8 0 0 1 820 56 V128"
        markerEnd={headOne}
      />
      <line
        className="kd-line"
        x1="160"
        y1="152"
        x2="184"
        y2="152"
        markerEnd={head}
      />
      <line
        className="kd-line kd-line-orch"
        x1="296"
        y1="152"
        x2="320"
        y2="152"
        markerEnd={headOrch}
      />
      <line
        className="kd-line kd-line-orch"
        x1="440"
        y1="152"
        x2="464"
        y2="152"
        markerEnd={headOrch}
      />
      <line
        className="kd-line kd-line-orch"
        x1="584"
        y1="152"
        x2="608"
        y2="152"
        markerEnd={headOrch}
      />
      <line
        className="kd-line kd-line-orch"
        x1="752"
        y1="152"
        x2="776"
        y2="152"
        markerEnd={headOrch}
      />
      <path
        className="kd-line kd-line-orch"
        d="M524 192 V208 A8 8 0 0 1 516 216 H388 A8 8 0 0 1 380 208 V192"
        markerEnd={headOrch}
      />

      <path
        className="kd-line kd-line-orch"
        d="M344 192 V208 A8 8 0 0 1 336 216 H96 A8 8 0 0 1 88 208 V192"
        markerEnd={headOrch}
      />

      <Tag x={96} y={86} width={64} text={t("kindDiaOrderSpecFirst")} />
      <Tag
        x={172}
        y={224}
        width={88}
        text={t("kindDiaOrderScope")}
        way="orch"
      />
      <Tag x={254} y={22} width={48} text={t("kindDiaOrderDirect")} way="one" />
      <Tag
        x={432}
        y={224}
        width={40}
        text={t("kindDiaOrderFixes")}
        way="orch"
      />

      <Node
        ctx={ctx}
        node="message"
        label={t("kindDiaOrderMessage")}
        ring={{ x: 24, y: 20, width: 128, height: 56, rx: 24 }}
        box={{ x: 28, y: 24, width: 120, height: 48, rx: 20 }}
        look="term"
      >
        <Label x={88} y={52} text={t("kindDiaOrderMessage")} />
      </Node>

      <Node
        ctx={ctx}
        node="planning"
        label={tc("station.planning")}
        ring={{ x: 12, y: 108, width: 152, height: 88, rx: 10 }}
        box={{ x: 16, y: 112, width: 144, height: 80, rx: 6 }}
        look="step"
      >
        <Mark x={24} y={118} width={56} text={station} />
        <Label x={88} y={148} text={tc("station.planning")} />
        <Sub x={88} y={166} text={t("kindDiaOrderPlanning1")} />
        <Sub x={88} y={181} text={t("kindDiaOrderPlanning2")} />
      </Node>

      <Node
        ctx={ctx}
        node="readyspec"
        label={t("kindDiaOrderReadySpec")}
        ring={{ x: 180, y: 108, width: 120, height: 88, rx: 10 }}
        box={{ x: 184, y: 112, width: 112, height: 80, rx: 6 }}
        look="focal"
      >
        <Label x={240} y={150} text={t("kindDiaOrderReadySpec")} />
        <Sub x={240} y={169} text={t("kindDiaOrderReadySpecSub")} dim />
      </Node>

      <Node
        ctx={ctx}
        node="onemodel"
        label={t("kindDiaOrderOneModel")}
        ring={{ x: 404, y: 16, width: 264, height: 64, rx: 10 }}
        box={{ x: 408, y: 20, width: 256, height: 56, rx: 6 }}
        look="step"
      >
        <Label x={536} y={44} text={t("kindDiaOrderOneModel")} />
        <Sub x={536} y={62} text={t("kindDiaOrderOneModelSub")} />
      </Node>

      <Node
        ctx={ctx}
        node="workshop"
        label={tc("station.workshop")}
        ring={{ x: 316, y: 108, width: 128, height: 88, rx: 10 }}
        box={{ x: 320, y: 112, width: 120, height: 80, rx: 6 }}
        look="step"
      >
        <Mark x={328} y={118} width={56} text={station} />
        <Label x={380} y={154} text={tc("station.workshop")} />
        <Sub x={380} y={173} text={t("kindDiaOrderWorkshopSub")} />
      </Node>

      <Node
        ctx={ctx}
        node="inspection"
        label={tc("station.inspection")}
        ring={{ x: 460, y: 108, width: 128, height: 88, rx: 10 }}
        box={{ x: 464, y: 112, width: 120, height: 80, rx: 6 }}
        look="step"
      >
        <Mark x={472} y={118} width={56} text={station} />
        <Label x={524} y={148} text={tc("station.inspection")} />
        <Sub x={524} y={166} text={t("kindDiaOrderInspection1")} />
        <Sub x={524} y={181} text={t("kindDiaOrderInspection2")} />
      </Node>

      <Node
        ctx={ctx}
        node="shipping"
        label={tc("station.shipping")}
        ring={{ x: 604, y: 108, width: 152, height: 88, rx: 10 }}
        box={{ x: 608, y: 112, width: 144, height: 80, rx: 6 }}
        look="step"
      >
        <Mark x={616} y={118} width={56} text={station} />
        <Label x={680} y={148} text={tc("station.shipping")} />
        <Sub x={680} y={166} text={t("kindDiaOrderShipping1")} />
        <Sub x={680} y={181} text={t("kindDiaOrderShipping2")} />
      </Node>

      <Node
        ctx={ctx}
        node="shipped"
        label={t("kindDiaOrderShipped")}
        ring={{ x: 772, y: 124, width: 96, height: 56, rx: 24 }}
        box={{ x: 776, y: 128, width: 88, height: 48, rx: 20 }}
        look="term"
      >
        <Label x={820} y={156} text={t("kindDiaOrderShipped")} />
      </Node>

      <line className="kd-rule" x1="16" y1="252" x2="864" y2="252" />
      <text className="kd-legend" x="16" y="270">
        {t("kindDiaOrderLegend")}
      </text>
      <line
        className="kd-line kd-line-one"
        x1="76"
        y1="266"
        x2="100"
        y2="266"
      />
      <text className="kd-legend-text" x="108" y="270">
        {t("kindDiaOrderLegendOneModel")}
      </text>
      <line
        className="kd-line kd-line-orch"
        x1="204"
        y1="266"
        x2="228"
        y2="266"
      />
      <text className="kd-legend-text" x="236" y="270">
        {t("kindDiaOrderLegendOrchestrated")}
      </text>
      <line className="kd-line" x1="340" y1="266" x2="364" y2="266" />
      <text className="kd-legend-text" x="372" y="270">
        {t("kindDiaOrderLegendShared")}
      </text>
    </Frame>
  );
}

function SpecDiagram({ selected, onSelect, detailId }: KindDiagramProps) {
  const { t } = useTranslation("composer");
  const ids = useSvgIds();
  const ctx = { selected, onSelect, detailId };
  const head = `url(#${ids.head})`;
  return (
    <Frame
      ids={ids}
      height={232}
      title={t("kindDiaSpecTitle")}
      desc={t("kindDiaSpecDesc")}
    >
      <line
        className="kd-line"
        x1="172"
        y1="100"
        x2="204"
        y2="100"
        markerEnd={head}
      />
      <line
        className="kd-line"
        x1="324"
        y1="100"
        x2="356"
        y2="100"
        markerEnd={head}
      />
      <line
        className="kd-line"
        x1="500"
        y1="100"
        x2="532"
        y2="100"
        markerEnd={head}
      />
      <line
        className="kd-line"
        x1="692"
        y1="100"
        x2="724"
        y2="100"
        markerEnd={head}
      />
      <path
        className="kd-line"
        d="M264 60 V44 A8 8 0 0 0 256 36 H108 A8 8 0 0 0 100 44 V60"
        markerEnd={head}
      />

      <path
        className="kd-line"
        d="M612 60 V44 A8 8 0 0 0 604 36 H436 A8 8 0 0 0 428 44 V60"
        markerEnd={head}
      />
      <path
        className="kd-line"
        d="M788 140 V156 A8 8 0 0 1 780 164 H436 A8 8 0 0 1 428 156 V140"
        markerEnd={head}
      />

      <Tag x={160} y={16} width={44} text={t("kindDiaSpecRevise")} />
      <Tag x={484} y={16} width={72} text={t("kindDiaSpecObjections")} />
      <Tag x={568} y={172} width={80} text={t("kindDiaSpecChanges")} />

      <Node
        ctx={ctx}
        node="mock"
        label={`${t("kindDiaSpecMock")}, ${t("kindDiaSpecOptional")}`}
        ring={{ x: 24, y: 56, width: 152, height: 88, rx: 10 }}
        box={{ x: 28, y: 60, width: 144, height: 80, rx: 6 }}
        look="opt"
      >
        <Label x={100} y={90} text={t("kindDiaSpecMock")} />
        <Sub x={100} y={110} text={t("kindDiaSpecMock1")} />
        <Sub x={100} y={125} text={t("kindDiaSpecMock2")} />
      </Node>

      <Node
        ctx={ctx}
        node="mockreview"
        label={t("kindDiaSpecMockReview")}
        ring={{ x: 200, y: 56, width: 128, height: 88, rx: 10 }}
        box={{ x: 204, y: 60, width: 120, height: 80, rx: 6 }}
        look="step"
      >
        <Label x={264} y={97} text={t("kindDiaSpecMockReview")} />
        <Sub x={264} y={116} text={t("kindDiaSpecMockReviewSub")} />
      </Node>

      <Node
        ctx={ctx}
        node="plan"
        label={t("kindDiaSpecPlan")}
        ring={{ x: 352, y: 56, width: 152, height: 88, rx: 10 }}
        box={{ x: 356, y: 60, width: 144, height: 80, rx: 6 }}
        look="step"
      >
        <Label x={428} y={90} text={t("kindDiaSpecPlan")} />
        <Sub x={428} y={110} text={t("kindDiaSpecPlan1")} />
        <Sub x={428} y={125} text={t("kindDiaSpecPlan2")} />
      </Node>

      <Node
        ctx={ctx}
        node="plancheck"
        label={t("kindDiaSpecPlanCheck")}
        ring={{ x: 528, y: 56, width: 168, height: 88, rx: 10 }}
        box={{ x: 532, y: 60, width: 160, height: 80, rx: 6 }}
        look="step"
      >
        <Label x={612} y={97} text={t("kindDiaSpecPlanCheck")} />
        <Sub x={612} y={116} text={t("kindDiaSpecPlanCheckSub")} />
      </Node>

      <Node
        ctx={ctx}
        node="readyspec"
        label={t("kindDiaSpecReadySpec")}
        ring={{ x: 720, y: 56, width: 136, height: 88, rx: 10 }}
        box={{ x: 724, y: 60, width: 128, height: 80, rx: 6 }}
        look="focal"
      >
        <Label x={788} y={97} text={t("kindDiaSpecReadySpec")} />
        <Sub x={788} y={116} text={t("kindDiaSpecReadySpecSub")} dim />
      </Node>

      <line className="kd-rule" x1="28" y1="196" x2="852" y2="196" />
      <text className="kd-legend" x="28" y="214">
        {t("kindDiaSpecLegend")}
      </text>
      <rect
        className="kd-legend-opt"
        x="88"
        y="204"
        width="24"
        height="12"
        rx="3"
      />
      <text className="kd-legend-text" x="120" y="214">
        {t("kindDiaSpecOptional")}
      </text>
    </Frame>
  );
}

function OrchDiagram({ selected, onSelect, detailId }: KindDiagramProps) {
  const { t } = useTranslation("composer");
  const { t: tc } = useTranslation("course");
  const ids = useSvgIds();
  const ctx = { selected, onSelect, detailId };
  const head = `url(#${ids.head})`;
  const workshop = tc("station.workshop");
  const inspection = tc("station.inspection");
  const shipping = tc("station.shipping");
  return (
    <Frame
      ids={ids}
      height={384}
      title={t("kindDiaOrchTitle")}
      desc={t("kindDiaOrchDesc")}
    >
      <line className="kd-lane" x1="16" y1="156" x2="864" y2="156" />
      <line className="kd-lane" x1="16" y1="268" x2="864" y2="268" />
      <text className="kd-lane-label" x="16" y="68">
        {t("kindDiaOrchLaneOrchestrator")}
      </text>
      <text className="kd-lane-label" x="16" y="180">
        {t("kindDiaOrchLaneBuilders")}
      </text>
      <text className="kd-lane-label" x="16" y="292">
        {t("kindDiaOrchLaneInspector")}
      </text>

      <line
        className="kd-line"
        x1="188"
        y1="100"
        x2="208"
        y2="100"
        markerEnd={head}
      />
      <line
        className="kd-line"
        x1="320"
        y1="100"
        x2="340"
        y2="100"
        markerEnd={head}
      />
      <line
        className="kd-line"
        x1="396"
        y1="140"
        x2="396"
        y2="172"
        markerEnd={head}
      />
      <path
        className="kd-line"
        d="M452 212 H508 A8 8 0 0 0 516 204 V140"
        markerEnd={head}
      />
      <path
        className="kd-line"
        d="M540 60 V44 A8 8 0 0 0 532 36 H404 A8 8 0 0 0 396 44 V60"
        markerEnd={head}
      />
      <line
        className="kd-line"
        x1="572"
        y1="140"
        x2="572"
        y2="284"
        markerEnd={head}
      />
      <path
        className="kd-line"
        d="M636 324 H640 A8 8 0 0 0 648 316 V252"
        markerEnd={head}
      />
      <line
        className="kd-line"
        x1="686"
        y1="252"
        x2="686"
        y2="284"
        markerEnd={head}
      />
      <line
        className="kd-line"
        x1="712"
        y1="284"
        x2="712"
        y2="140"
        markerEnd={head}
      />
      <line
        className="kd-line"
        x1="728"
        y1="100"
        x2="752"
        y2="100"
        markerEnd={head}
      />

      <path
        className="kd-line"
        d="M804 324 H816 A8 8 0 0 0 824 316 V220 A8 8 0 0 0 816 212 H696"
        markerEnd={head}
      />
      <path className="kd-line" d="M660 140 V172" markerEnd={head} />

      <Tag x={434} y={16} width={68} text={t("kindDiaOrchNextUnit")} />
      <Tag x={744} y={194} width={56} text={t("kindDiaOrchNotMet")} />
      <Tag x={624} y={150} width={30} text={t("kindDiaOrchRed")} />
      <Tag x={504} y={234} width={60} text={t("kindDiaOrchLastUnit")} />

      <Node
        ctx={ctx}
        node="readyspec"
        label={t("kindDiaOrchReadySpec")}
        ring={{ x: 100, y: 72, width: 92, height: 56, rx: 24 }}
        box={{ x: 104, y: 76, width: 84, height: 48, rx: 20 }}
        look="focal"
      >
        <Label x={146} y={104} text={t("kindDiaOrchReadySpec")} />
      </Node>

      <Node
        ctx={ctx}
        node="breakdown"
        label={t("kindDiaOrchBreakdown")}
        ring={{ x: 204, y: 56, width: 120, height: 88, rx: 10 }}
        box={{ x: 208, y: 60, width: 112, height: 80, rx: 6 }}
        look="step"
      >
        <Label x={264} y={90} text={t("kindDiaOrchBreakdown")} />
        <Sub x={264} y={110} text={t("kindDiaOrchBreakdown1")} />
        <Sub x={264} y={125} text={t("kindDiaOrchBreakdown2")} />
      </Node>

      <Node
        ctx={ctx}
        node="brief"
        label={`${t("kindDiaOrchBrief")}, ${workshop}`}
        ring={{ x: 336, y: 56, width: 120, height: 88, rx: 10 }}
        box={{ x: 340, y: 60, width: 112, height: 80, rx: 6 }}
        look="step"
      >
        <Mark x={348} y={66} width={64} text={workshop} />
        <Label x={396} y={102} text={t("kindDiaOrchBrief")} />
        <Sub x={396} y={121} text={t("kindDiaOrchBriefSub")} />
      </Node>

      <Node
        ctx={ctx}
        node="check"
        label={`${t("kindDiaOrchCheck")}, ${workshop}`}
        ring={{ x: 480, y: 56, width: 120, height: 88, rx: 10 }}
        box={{ x: 484, y: 60, width: 112, height: 80, rx: 6 }}
        look="step"
      >
        <Mark x={492} y={66} width={64} text={workshop} />
        <Label x={540} y={102} text={t("kindDiaOrchCheck")} />
        <Sub x={540} y={121} text={t("kindDiaOrchCheckSub")} />
      </Node>

      <Node
        ctx={ctx}
        node="gate"
        label={`${t("kindDiaOrchGate")}, ${inspection}`}
        ring={{ x: 620, y: 56, width: 112, height: 88, rx: 10 }}
        box={{ x: 624, y: 60, width: 104, height: 80, rx: 6 }}
        look="step"
      >
        <Mark x={632} y={66} width={76} text={inspection} />
        <Label x={676} y={102} text={t("kindDiaOrchGate")} />
        <Sub x={676} y={121} text={t("kindDiaOrchGateSub")} />
      </Node>

      <Node
        ctx={ctx}
        node="ship"
        label={`${t("kindDiaOrchShip")} ${t("kindDiaOrchShip1")}, ${shipping}`}
        ring={{ x: 748, y: 56, width: 120, height: 88, rx: 10 }}
        box={{ x: 752, y: 60, width: 112, height: 80, rx: 6 }}
        look="step"
      >
        <Mark x={760} y={66} width={64} text={shipping} />
        <Label x={808} y={98} text={t("kindDiaOrchShip")} />
        <Sub x={808} y={115} text={t("kindDiaOrchShip1")} dim />
        <Sub x={808} y={130} text={t("kindDiaOrchShip2")} dim />
      </Node>

      <Node
        ctx={ctx}
        node="build"
        label={`${t("kindDiaOrchBuild")}, ${workshop}`}
        ring={{ x: 336, y: 168, width: 120, height: 88, rx: 10 }}
        box={{ x: 340, y: 172, width: 112, height: 80, rx: 6 }}
        look="step"
      >
        <Mark x={348} y={178} width={64} text={workshop} />
        <Label x={396} y={210} text={t("kindDiaOrchBuild")} />
        <Sub x={396} y={227} text={t("kindDiaOrchBuild1")} />
        <Sub x={396} y={242} text={t("kindDiaOrchBuild2")} />
      </Node>

      <Node
        ctx={ctx}
        node="fixes"
        label={`${t("kindDiaOrchFixes")}, ${workshop}`}
        ring={{ x: 588, y: 168, width: 112, height: 88, rx: 10 }}
        box={{ x: 592, y: 172, width: 104, height: 80, rx: 6 }}
        look="step"
      >
        <Mark x={600} y={178} width={64} text={workshop} />
        <Label x={644} y={210} text={t("kindDiaOrchFixes")} />
        <Sub x={644} y={227} text={t("kindDiaOrchFixes1")} />
        <Sub x={644} y={242} text={t("kindDiaOrchFixes2")} />
      </Node>

      <Node
        ctx={ctx}
        node="review"
        label={`${t("kindDiaOrchReview")}, ${inspection}`}
        ring={{ x: 504, y: 280, width: 136, height: 88, rx: 10 }}
        box={{ x: 508, y: 284, width: 128, height: 80, rx: 6 }}
        look="step"
      >
        <Mark x={516} y={290} width={76} text={inspection} />
        <Label x={572} y={326} text={t("kindDiaOrchReview")} />
        <Sub x={572} y={345} text={t("kindDiaOrchReviewSub")} />
      </Node>

      <Node
        ctx={ctx}
        node="acceptance"
        label={`${t("kindDiaOrchAcceptance")}, ${inspection}`}
        ring={{ x: 672, y: 280, width: 136, height: 88, rx: 10 }}
        box={{ x: 676, y: 284, width: 128, height: 80, rx: 6 }}
        look="step"
      >
        <Mark x={684} y={290} width={76} text={inspection} />
        <Label x={740} y={326} text={t("kindDiaOrchAcceptance")} />
        <Sub x={740} y={345} text={t("kindDiaOrchAcceptanceSub")} />
      </Node>
    </Frame>
  );
}
