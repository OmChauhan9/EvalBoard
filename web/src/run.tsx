import { useEffect, useState } from "react";
import {
  ArrowLeft,
  CheckCircle2,
  CircleX,
  Cpu,
  Plus,
  Tag,
  Terminal,
  X,
} from "lucide-react";
import {
  request,
  suitePath,
  useData,
  type Bug,
  type Benchmark,
  type Case,
  type Detail,
  type Finding,
  type Span,
} from "./api";
import {
  duration,
  Loading,
  Model,
  Status,
  cost,
  date,
  sources,
  pct,
  suiteName,
  tokens,
  total,
} from "./ui";

type Write = (path: string, method: string, body?: object) => Promise<boolean>;
type Actions = { write: Write; busy: boolean };
export function RunView({ id, revision }: { id: number; revision: number }) {
  const [changes, reload] = useState(0);
  const { data, error } = useData<Detail>("runs/" + id, revision + changes);
  const [index, choose] = useState(0);
  const [busy, setBusy] = useState(false);
  const [failure, fail] = useState("");
  const write: Write = async (path, method, body) => {
    if (busy) return false;
    setBusy(true);
    fail("");
    try {
      await request(path, method, body);
      reload((v) => v + 1);
      return true;
    } catch (e) {
      fail((e as Error).message);
      return false;
    } finally {
      setBusy(false);
    }
  };
  if (!data) return <Loading error={error} />;
  const c = data.cases[index],
    m = data.review_metrics;
  return (
    <>
      <a className="back" href={"#" + suitePath(data.suite_name)}>
        <ArrowLeft />
        {suiteName(data.suite_name)}
      </a>
      <div className="line wrap run-title">
        <h1>Run #{id}</h1>
        <Model v={data} compact />
        <span className="effort">{data.effort}</span>
      </div>
      <p className="description">
        {[
          sources[data.source],
          date(data.started_at),
          data.repo,
          data.commit_sha,
        ]
          .filter(Boolean)
          .join(" · ")}
      </p>
      <dl className="metrics">
        <div>
          <dt>Cases passed</dt>
          <dd>
            {data.ungraded ? "Ungraded" : data.passed + " / " + data.total}
          </dd>
        </div>
        <div>
          <dt>Wall time</dt>
          <dd>{duration(data.duration_ns)}</dd>
        </div>
        <div
          title={
            (data.usage.input_tokens || 0) +
            " in · " +
            (data.usage.output_tokens || 0) +
            " out"
          }
        >
          <dt>Tokens</dt>
          <dd>{tokens(total(data.usage))}</dd>
        </div>
        <div>
          <dt>Cost</dt>
          <dd>{cost(data.usage.cost_usd)}</dd>
        </div>
        {m && (
          <>
            <div>
              <dt>Findings</dt>
              <dd>{m.findings}</dd>
            </div>
            <div>
              <dt>Recall</dt>
              <dd>{m.ground_truth ? pct(m.recall_pct) : "—"}</dd>
            </div>
            <div>
              <dt>Wrong %</dt>
              <dd>{m.findings > m.unreviewed ? pct(m.wrong_pct) : "—"}</dd>
            </div>
          </>
        )}
      </dl>
      {failure && (
        <p className="bad" role="alert">
          {failure}
        </p>
      )}
      <div className="inspect">
        <aside>
          <h3>Cases</h3>
          {data.cases.map((item, i) => (
            <button
              key={item.id}
              onClick={() => {
                choose(i);
                fail("");
              }}
              aria-pressed={index === i}
            >
              {item.case_id}
              <span className="line">
                <Status status={data.ungraded ? "Ungraded" : item.status} />
                {duration(item.duration_ns)}
              </span>
            </button>
          ))}
        </aside>
        {c && (
          <CaseView
            key={c.id}
            item={c}
            name={data.suite_name}
            write={write}
            busy={busy}
          />
        )}
      </div>
    </>
  );
}

function CaseView({
  item: c,
  name,
  ...actions
}: Actions & { item: Case; name: string }) {
  const [tab, select] = useState(c.review_metrics ? "Findings" : "Trace");
  return (
    <section className="case">
      <div className="line wrap">
        <h3>{c.case_id}</h3>
        <small>
          {c.health.tool_calls} tool{" "}
          {c.health.tool_calls === 1 ? "call" : "calls"} ·{" "}
          {c.health.failed_tool_calls} failed · {c.health.retry_loops} retry
          loops
        </small>
      </div>
      {c.error_msg && <pre className="bad">{c.error_msg}</pre>}
      <Tags item={c} {...actions} />
      <div className="tabs">
        {[
          "Trace",
          "Checks",
          "Output",
          ...(c.diff ? ["Diff"] : []),
          "Findings",
        ].map((t) => (
          <button key={t} aria-pressed={tab === t} onClick={() => select(t)}>
            {t}{" "}
            {t === "Checks"
              ? c.verdicts?.length
              : t === "Findings"
                ? c.findings?.length
                : t === "Trace"
                  ? c.spans?.length
                  : null}
          </button>
        ))}
      </div>
      {tab === "Trace" && <Waterfall item={c} {...actions} />}
      {tab === "Findings" && <Triage item={c} name={name} {...actions} />}
      {tab === "Checks" &&
        (c.verdicts?.length ? (
          c.verdicts.map((v, i) => (
            <div className="check" key={i}>
              <div className="line">
                {v.Pass ? (
                  <CheckCircle2 size={16} className="good" />
                ) : (
                  <CircleX size={16} className="bad" />
                )}
                <code>{v.Check}</code>
                <Status status={v.Pass ? "PASS" : "FAIL"} />
              </div>
              {v.Detail && <pre>{v.Detail}</pre>}
            </div>
          ))
        ) : (
          <p>No checks ran. Imported sessions skip sandbox tests.</p>
        ))}
      {tab === "Output" && <pre>{c.output_text || "No output recorded."}</pre>}
      {tab === "Diff" && (
        <pre>
          {c.diff?.split("\n").map((l, i) => (
            <div
              key={i}
              className={
                l.startsWith("+") ? "good" : l.startsWith("-") ? "bad" : ""
              }
            >
              {l + "\n"}
            </div>
          ))}
        </pre>
      )}
    </section>
  );
}
function Tags({
  item,
  span,
  write,
  busy,
}: Actions & { item: Case; span?: Span }) {
  const tags = item.tags?.filter((t) => t.span_id === span?.id) || [];
  return (
    <div className="line wrap tags">
      <label className="tag-select">
        <Tag size={13} />
        Tag {span ? "span" : "case"}
        <select
          aria-label={span ? "Tag span" : "Tag case"}
          value=""
          disabled={busy}
          onChange={(e) =>
            void write("cases/" + item.id + "/tags", "POST", {
              tag: e.target.value,
              span_id: span?.id,
            })
          }
        >
          <option value="" disabled>
            Failure mode
          </option>
          {[
            "missing_context",
            "tool_loop",
            "hallucinated_api",
            "ignored_rule",
          ].map((t) => (
            <option key={t} disabled={tags.some((tag) => tag.tag === t)}>
              {t}
            </option>
          ))}
        </select>
      </label>
      {tags.map((t) => (
        <button
          key={t.id}
          title={t.note}
          aria-label={"Remove " + t.tag}
          disabled={busy}
          onClick={() => void write("tags/" + t.id, "DELETE")}
        >
          {t.tag}
          <X size={12} />
        </button>
      ))}
    </div>
  );
}
function Waterfall({ item, ...actions }: Actions & { item: Case }) {
  const [selected, pick] = useState(0);
  const spans = item.spans || [];
  const s = spans[selected];
  if (!s) return <p>No spans recorded for this case.</p>;
  const end = spans.reduce(
    (n, x) => Math.max(n, x.start_ns + x.duration_ns),
    item.duration_ns,
  );
  return (
    <>
      <h3>Span waterfall</h3>
      <div className="waterfall">
        <div className="axis">
          <span>Span</span>
          <div>
            <span>0</span>
            <span>{duration(end / 2)}</span>
            <span>{duration(end)}</span>
          </div>
          <span>Time</span>
        </div>
        {spans.map((x, i) => (
          <button
            key={x.id}
            title={x.name + " · " + duration(x.start_ns)}
            aria-pressed={i === selected}
            onClick={() => pick(i)}
          >
            <span className="line">
              {x.kind === "llm" ? <Cpu size={15} /> : <Terminal size={15} />}
              <span>{x.name}</span>
              {x.failed && <CircleX size={14} className="bad" />}
              {item.tags?.some((t) => t.span_id === x.id) && <Tag size={12} />}
            </span>
            <span className="lane">
              <i
                className={x.failed ? "failed" : x.kind}
                style={{
                  left:
                    Math.min(99, (x.start_ns / Math.max(end, 1)) * 100) + "%",
                  width: (x.duration_ns / Math.max(end, 1)) * 100 + "%",
                }}
              />
            </span>
            <span>{duration(x.duration_ns)}</span>
          </button>
        ))}
      </div>
      <div className="payload" key={s.id}>
        <h3>{s.name}</h3>
        <small>
          {s.kind.toUpperCase()} · starts at {duration(s.start_ns)} ·{" "}
          {duration(s.duration_ns)} · {tokens(total(s.usage))} tokens
        </small>
        <Tags item={item} span={s} {...actions} />
        <h4>Input</h4>
        <pre>{s.input || "No input recorded."}</pre>
        <h4>Output</h4>
        <pre>{s.output || "No output recorded."}</pre>
      </div>
    </>
  );
}
const labels = ["valid", "plausible", "wrong", "unreviewed"];
function Triage({
  item,
  name,
  write,
  busy,
}: Actions & { item: Case; name: string }) {
  const { data, error } = useData<Benchmark>(suitePath(name));
  const findings = item.findings || [];
  const [index, choose] = useState(
    Math.max(
      0,
      findings.findIndex((f) => f.label === "unreviewed"),
    ),
  );
  const [title, setTitle] = useState("");
  const current = findings[index];
  useEffect(() => {
    if (index > 0 && current)
      document
        .querySelector<HTMLElement>(".finding .plain[aria-pressed=true]")
        ?.scrollIntoView({ block: "nearest" });
  }, [current?.id]);
  const bugs = data?.ground_truth_by_case[item.case_id] || [];
  const update = async (f: Finding, patch: Partial<Finding>) => {
    if (
      (await write("findings/" + f.id, "PATCH", patch)) &&
      patch.label &&
      patch.label !== "unreviewed"
    ) {
      choose(Math.min(index + 1, findings.length - 1));
    }
  };
  useEffect(() => {
    function key(e: KeyboardEvent) {
      if (
        busy ||
        !current ||
        e.repeat ||
        e.ctrlKey ||
        e.metaKey ||
        e.altKey ||
        document.querySelector("dialog[open]") ||
        (e.target as HTMLElement)?.matches(
          "input,textarea,select,[contenteditable]",
        )
      )
        return;
      const label = labels.find((l) => l[0] === e.key.toLowerCase());
      if (label) {
        e.preventDefault();
        void update(current, { label });
      }
      if (e.key === "ArrowDown" || e.key === "ArrowUp") {
        e.preventDefault();
        choose(
          Math.min(
            findings.length - 1,
            Math.max(0, index + (e.key === "ArrowDown" ? 1 : -1)),
          ),
        );
      }
    }
    window.addEventListener("keydown", key);
    return () => window.removeEventListener("keydown", key);
  });
  return (
    <>
      <div className="line wrap">
        <h3>Review findings</h3>
        <small>↑ ↓ select · V valid · P plausible · W wrong · U reset</small>
      </div>
      {findings.map((f, i) => (
        <div className="finding" key={f.id}>
          <button
            className="plain"
            disabled={busy}
            aria-pressed={index === i}
            onClick={() => choose(i)}
          >
            {f.title}
            <span className={f.label}>{f.label}</span>
          </button>
          {i === index && (
            <>
              {f.file_path && (
                <code>
                  {f.file_path}
                  {f.line ? ":" + f.line : ""}
                </code>
              )}
              <p>{f.detail}</p>
              <div className="line wrap">
                {labels.map((label) => (
                  <button
                    key={label}
                    className={label}
                    disabled={busy}
                    aria-pressed={label === f.label}
                    onClick={() => void update(f, { label })}
                  >
                    {label}
                  </button>
                ))}
              </div>
              {!!bugs.length && (
                <Match
                  bugs={bugs}
                  finding={f}
                  busy={busy}
                  change={(ground_truth_id) =>
                    void update(f, { ground_truth_id })
                  }
                />
              )}
            </>
          )}
        </div>
      ))}
      {error && <p role="alert">{error}</p>}
      <form
        className="line add"
        onSubmit={async (e) => {
          e.preventDefault();
          if (
            await write("cases/" + item.id + "/findings", "POST", { title })
          ) {
            setTitle("");
            choose(findings.length);
          }
        }}
      >
        <input
          value={title}
          onChange={(e) => setTitle(e.target.value)}
          placeholder="Describe a finding"
          aria-label="Finding title"
        />
        <button disabled={!title.trim() || busy}>
          <Plus size={14} />
          Add finding
        </button>
      </form>
    </>
  );
}
function Match({
  bugs,
  finding,
  busy,
  change,
}: {
  bugs: Bug[];
  finding: Finding;
  busy: boolean;
  change: (id: string) => void;
}) {
  const match = bugs.find((b) => b.id === finding.ground_truth_id);
  return (
    <label>
      Ground truth
      <select
        disabled={busy}
        value={finding.ground_truth_id || ""}
        onChange={(e) => change(e.target.value)}
      >
        <option value="">No matching bug</option>
        {bugs.map((b) => (
          <option key={b.id} value={b.id}>
            {b.title}
          </option>
        ))}
      </select>
      <small>
        {match?.description} Only valid matches count toward recall.
      </small>
    </label>
  );
}
