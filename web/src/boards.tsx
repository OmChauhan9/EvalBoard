import { useState } from "react";
import {
  ArrowDown,
  ArrowUp,
  ChevronRight,
  ChartNoAxesColumn,
  CircleHelp,
  Database,
  ArrowLeft,
  Settings2,
} from "lucide-react";
import {
  type Standing,
  type Benchmark,
  type Run,
  type Analysis,
  type Suite,
  useData,
  request,
  suitePath,
  runPath,
} from "./api";
import {
  Model,
  RunTable,
  Loading,
  Score,
  Select,
  SourceFilter,
  SuiteIcon,
  pct,
  cost,
  duration,
  suiteName,
  tokens,
  variantKey,
} from "./ui";

type BoardProps = { suites: Suite[]; revision: number };
type SortKey =
  | "score_pct"
  | "wrong_pct"
  | "avg_duration_ms"
  | "total_tokens"
  | "total_cost_usd"
  | "run_count";
const columns: [SortKey, string][] = [
  ["score_pct", "Score"],
  ["wrong_pct", "Wrong %"],
  ["avg_duration_ms", "Avg time"],
  ["total_tokens", "Tokens"],
  ["total_cost_usd", "Cost"],
  ["run_count", "Runs"],
];

export function Standings({
  suites,
  revision,
  refresh,
}: BoardProps & { refresh: () => void }) {
  const [source, setSource] = useState("");
  const [effort, setEffort] = useState("");
  const [help, setHelp] = useState(false);
  const [seed, setSeed] = useState("");
  const [sort, setSort] = useState<SortKey>("score_pct");
  const [direction, order] = useState(-1);
  const { data, error } = useData<{ rows: Standing[] }>(
    "standings?source=" + source,
    revision,
  );
  const rows = (data?.rows || []).filter((v) => !effort || v.effort === effort);
  const efforts = Array.from(
    new Set(data?.rows.map((v) => v.effort).filter(Boolean)),
  );
  const ranked = rows.toSorted((a, b) => direction * (a[sort] - b[sort]));
  const Arrow = direction === 1 ? ArrowUp : ArrowDown;
  const seedDemo = async () => {
    setSeed("Loading…");
    try {
      await request("demo/seed", "POST");
      refresh();
      setSeed("");
    } catch (e) {
      setSeed((e as Error).message);
    }
  };
  return (
    <>
      <div className="toolbar">
        <div className="line">
          <SourceFilter
            source={source}
            set={(v) => {
              setSource(v);
              setEffort("");
            }}
          />
          <Select
            label="Effort"
            value={effort}
            change={setEffort}
            icon={<Settings2 size={16} />}
          >
            <option value="">All efforts</option>
            {efforts.map((e) => (
              <option key={e} value={e}>
                {e}
              </option>
            ))}
          </Select>
        </div>
        <button
          className="plain"
          aria-expanded={help}
          onClick={() => setHelp(!help)}
        >
          <CircleHelp size={15} />
          How scoring works
        </button>
      </div>
      {help && (
        <p className="help">
          Each benchmark gets equal weight. Score uses case pass rate or recall
          for reviews with a rubric. Wrong % uses failed and errored cases or
          the share of labeled findings marked wrong. Time is per case. Tokens
          and cost are totals when reported. Rankings use up to 1,000 recent
          runs and omit ungraded imports. Coverage varies by model.
        </p>
      )}
      {!data ? (
        <Loading error={error} />
      ) : !rows.length ? (
        <div className="empty">
          <h3>
            {source || effort
              ? "No ranked runs match these filters"
              : "No scores yet"}
          </h3>
          {source || effort ? (
            <button
              onClick={() => {
                setSource("");
                setEffort("");
              }}
            >
              Clear filters
            </button>
          ) : (
            <>
              <p>
                Grade a session against a benchmark or try a set of local
                examples.
              </p>
              <button disabled={seed === "Loading…"} onClick={seedDemo}>
                <Database size={15} />
                Load demo data
              </button>{" "}
              {seed}
            </>
          )}
        </div>
      ) : (
        <div className="table standings">
          <table>
            <thead>
              <tr>
                <th>#</th>
                <th>Model</th>
                <th>Effort</th>
                {columns.map(([key, label]) => (
                  <th
                    key={key}
                    aria-sort={
                      sort === key
                        ? direction === 1
                          ? "ascending"
                          : "descending"
                        : "none"
                    }
                  >
                    <button
                      className="plain"
                      onClick={() => {
                        order(
                          sort === key
                            ? -direction
                            : key === "wrong_pct" || key === "avg_duration_ms"
                              ? 1
                              : -1,
                        );
                        setSort(key);
                      }}
                    >
                      {label}
                      {sort === key && <Arrow size={14} />}
                    </button>
                  </th>
                ))}
                <th />
              </tr>
            </thead>
            <tbody>
              {ranked.map((v) => (
                <tr
                  key={variantKey(v)}
                  onClick={() => (location.hash = runPath(v.latest_run_id))}
                  title={"Open latest run #" + v.latest_run_id}
                >
                  <td className="rank">{rows.indexOf(v) + 1}</td>
                  <td>
                    <a href={runPath(v.latest_run_id)}>
                      <Model v={v} />
                    </a>
                  </td>
                  <td>
                    <span className="effort">{v.effort || "—"}</span>
                  </td>
                  <td>
                    <Score value={v.score_pct} />
                  </td>
                  <td className={v.wrong_pct ? "warm" : ""}>
                    {pct(v.wrong_pct)}
                  </td>
                  <td>{duration(v.avg_duration_ms * 1e6)}</td>
                  <td>{tokens(v.total_tokens)}</td>
                  <td>{cost(v.total_cost_usd)}</td>
                  <td>{v.run_count}</td>
                  <td>
                    <ChevronRight />
                  </td>
                </tr>
              ))}
            </tbody>
          </table>
        </div>
      )}
      <div className="section-title">
        <h2>
          Benchmarks <span>{suites.length}</span>
        </h2>
        {!!rows.length && (
          <span className="legend">
            Low{" "}
            {[1, 2, 3, 4, 5].map((n) => (
              <i className={"heat h" + n} key={n} />
            ))}{" "}
            High
          </span>
        )}
      </div>
      <div className="table matrix">
        <table>
          <thead>
            <tr>
              <th>Benchmark</th>
              <th>Cases</th>
              <th>Runs</th>
              {ranked.map((v) => (
                <th key={variantKey(v)}>
                  <Model v={v} compact />
                  {rows.filter((x) => x.model === v.model).length > 1 && (
                    <small>
                      {v.runner} · {v.effort}
                    </small>
                  )}
                </th>
              ))}
              <th />
            </tr>
          </thead>
          <tbody>
            {suites.map((s) => {
              const link = "#" + suitePath(s.name);
              return (
                <tr key={s.name} onClick={() => (location.hash = link)}>
                  <td>
                    <a className="line" href={link}>
                      <SuiteIcon name={s.name} />
                      {suiteName(s.name)}
                    </a>
                  </td>
                  <td>{s.case_count ?? "—"}</td>
                  <td>
                    {rows.reduce(
                      (sum, v) => sum + (v.benchmarks[s.name]?.runs || 0),
                      0,
                    )}
                  </td>
                  {ranked.map((v) => {
                    const b = v.benchmarks[s.name];
                    return (
                      <td key={variantKey(v)}>
                        {b ? (
                          <span
                            className={
                              "heat h" +
                              (b.score_pct >= 95
                                ? 5
                                : b.score_pct >= 85
                                  ? 4
                                  : b.score_pct >= 75
                                    ? 3
                                    : b.score_pct >= 60
                                      ? 2
                                      : 1)
                            }
                          >
                            {pct(b.score_pct)}
                          </span>
                        ) : (
                          <span className="missing">—</span>
                        )}
                      </td>
                    );
                  })}
                  <td>
                    <ChevronRight />
                  </td>
                </tr>
              );
            })}
          </tbody>
        </table>
      </div>
    </>
  );
}

export function Breakdown({
  name,
  revision,
}: {
  name: string;
  revision: number;
}) {
  const { data: b, error } = useData<Benchmark>(
    suitePath(name) + "?limit=200",
    revision,
  );
  if (!b) return <Loading error={error} />;
  const review = b.variants.some((v) => v.review?.ground_truth);
  return (
    <>
      <a className="back" href="#">
        <ArrowLeft /> Standings
      </a>
      <h1>{suiteName(b.suite_name)}</h1>
      {b.description && <p className="description">{b.description}</p>}
      {!!b.variants.length && (
        <div className="table">
          <table>
            <thead>
              <tr>
                <th>Model</th>
                <th>Effort</th>
                {review ? (
                  <>
                    <th>Findings</th>
                    <th>Valid</th>
                    <th>Plausible</th>
                    <th>Wrong</th>
                    <th>Recall</th>
                  </>
                ) : (
                  <>
                    <th>Passed</th>
                    <th>Score</th>
                  </>
                )}
                <th>Wrong %</th>
                <th>Avg time</th>
                <th>Runs</th>
                <th />
              </tr>
            </thead>
            <tbody>
              {b.variants.map((v) => (
                <tr
                  key={variantKey(v)}
                  onClick={() => (location.hash = runPath(v.latest_run_id))}
                  title={"Open latest run #" + v.latest_run_id}
                >
                  <td>
                    <a href={runPath(v.latest_run_id)}>
                      <Model v={v} />
                    </a>
                  </td>
                  <td className="effort">{v.effort || "—"}</td>
                  {review ? (
                    <>
                      <td>{v.review?.findings ?? "—"}</td>
                      <td className="good">{v.review?.valid ?? "—"}</td>
                      <td className="warm">{v.review?.plausible ?? "—"}</td>
                      <td className="bad">{v.review?.wrong ?? "—"}</td>
                      <td>
                        {v.review?.ground_truth
                          ? pct(v.review.recall_pct)
                          : "—"}
                      </td>
                    </>
                  ) : (
                    <>
                      <td>
                        {v.passed} / {v.cases}
                      </td>
                      <td>
                        <Score value={v.score_pct} />
                      </td>
                    </>
                  )}
                  <td>{pct(v.wrong_pct)}</td>
                  <td>{duration(v.avg_duration_ms * 1e6)}</td>
                  <td>{v.runs}</td>
                  <td>
                    <ChevronRight />
                  </td>
                </tr>
              ))}
            </tbody>
          </table>
        </div>
      )}
      <h2>Recent runs</h2>
      <RunTable runs={b.runs} />
    </>
  );
}

export function History({ suites, revision }: BoardProps) {
  const [source, setSource] = useState("");
  const [name, setName] = useState("");
  const { data, error } = useData<{ runs: Run[] }>(
    "runs?limit=200&" + new URLSearchParams({ source, suite: name }),
    revision,
  );
  return (
    <>
      <div className="toolbar">
        <div className="line">
          <SourceFilter source={source} set={setSource} />
          <SuiteFilter {...{ suites, name, setName }} />
        </div>
        <small>Latest 200 runs</small>
      </div>
      {data ? <RunTable runs={data.runs} /> : <Loading error={error} />}
    </>
  );
}

function SuiteFilter({
  suites,
  name,
  setName,
}: {
  suites: Suite[];
  name: string;
  setName: (name: string) => void;
}) {
  return (
    <Select
      label="Benchmark"
      value={name}
      change={setName}
      icon={<ChartNoAxesColumn size={15} />}
    >
      <option value="">All benchmarks</option>
      {suites.map((s) => (
        <option key={s.name} value={s.name}>
          {suiteName(s.name)}
        </option>
      ))}
    </Select>
  );
}

export function Errors({ suites, revision }: BoardProps) {
  const [name, setName] = useState("");
  const { data, error } = useData<Analysis>(
    "error-analysis?suite=" + encodeURIComponent(name),
    revision,
  );
  return (
    <>
      <div className="toolbar">
        <SuiteFilter {...{ suites, name, setName }} />
      </div>
      {!data ? (
        <Loading error={error} />
      ) : (
        <>
          <dl className="metrics">
            <div>
              <dt>Cases</dt>
              <dd>{data.total_cases}</dd>
            </div>
            <div>
              <dt>Failed cases</dt>
              <dd>{data.failed_cases}</dd>
            </div>
            <div>
              <dt>Failed tool calls</dt>
              <dd>{data.total_failed_tool_calls}</dd>
            </div>
            <div>
              <dt>Retry loops</dt>
              <dd>{data.total_retry_loops}</dd>
            </div>
          </dl>
          <h2>Failure tags</h2>
          {data.tags?.length ? (
            <div className="panel">
              {data.tags.map((t) => (
                <div className="line tag-row" key={t.tag}>
                  <code>{t.tag}</code>
                  <progress
                    value={t.count}
                    max={Math.max(...data.tags!.map((x) => x.count))}
                  />
                  {t.count}
                </div>
              ))}
            </div>
          ) : (
            <p className="empty">
              Add a tag to a case or span in a run to see it here.
            </p>
          )}
        </>
      )}
    </>
  );
}
