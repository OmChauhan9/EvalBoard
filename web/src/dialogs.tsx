import { useEffect, useRef, useState, type FormEvent } from "react";
import { FileUp, Play, Upload, X } from "lucide-react";
import { request, useData, type Detail, type Session, type Suite } from "./api";
import { date, Loading, suiteName, Status } from "./ui";

type Props = { suites: Suite[]; initial?: string; done: (id: number) => void };
export function Dialog({
  close,
  mode,
  ...props
}: Props & { close: () => void; mode: "import" | "run" }) {
  const ref = useRef<HTMLDialogElement>(null);
  useEffect(() => {
    const dialog = ref.current!;
    dialog.showModal();
    return () => dialog.close();
  }, []);
  return (
    <dialog ref={ref} onCancel={close} aria-labelledby="dialog-title">
      <div className="dialog-title">
        <h2 id="dialog-title">
          {mode === "import" ? "Import session" : "Run benchmark"}
        </h2>
        <button className="plain" onClick={close} aria-label="Close">
          <X size={19} />
        </button>
      </div>
      {mode === "import" ? <Import {...props} /> : <Launch {...props} />}
    </dialog>
  );
}
function Import({ suites, initial, done }: Props) {
  const { data, error } = useData<{ sessions: Session[] }>(
    "sessions?limit=100",
  );
  const [query, search] = useState("");
  const [file, pickFile] = useState<File>();
  const [path, pickPath] = useState("");
  const [name, choose] = useState(initial || "");
  const [caseID, chooseCase] = useState("");
  const [busy, saving] = useState(false);
  const [failure, fail] = useState("");
  const suite = suites.find((s) => s.name === name);
  const task = suite?.cases?.find((c) => c.id === caseID);
  const sessions = data?.sessions.filter((s) =>
    [s.project, s.model, s.prompt_preview, s.source, s.session_id]
      .join(" ")
      .toLowerCase()
      .includes(query.toLowerCase()),
  );
  function upload(f?: File) {
    if (!f) return;
    pickPath("");
    pickFile(f);
    fail(
      f.size > 25 * 1024 * 1024
        ? "This file exceeds the 25 MiB request limit. Use CLI import for larger files."
        : "",
    );
  }
  async function submit(e: FormEvent<HTMLFormElement>) {
    e.preventDefault();
    const fields = Object.fromEntries(new FormData(e.currentTarget));
    saving(true);
    fail("");
    try {
      const result = await request<Detail>("import", "POST", {
        ...fields,
        path,
        content: await file?.text(),
        suite: suite?.file,
        benchmark: name || fields.benchmark,
        case_id: caseID || fields.case_id,
      });
      done(result.id);
    } catch (err) {
      fail((err as Error).message);
      saving(false);
    }
  }
  return (
    <form onSubmit={submit}>
      <label
        className="drop"
        onDragOver={(e) => e.preventDefault()}
        onDrop={(e) => {
          e.preventDefault();
          upload(e.dataTransfer.files[0]);
        }}
      >
        <FileUp size={20} />
        {file ? file.name : "Drop a JSONL transcript or browse files"}
        <input
          type="file"
          aria-label="Upload transcript"
          accept=".jsonl,.ndjson,.json"
          onChange={(e) => {
            upload(e.target.files?.[0]);
            e.target.value = "";
          }}
        />
      </label>
      {!file ? (
        <>
          <input
            aria-label="Search local sessions"
            type="search"
            placeholder="Search recent local sessions"
            value={query}
            onChange={(e) => {
              search(e.target.value);
              pickPath("");
            }}
          />
          <div className="inbox">
            {!sessions ? (
              <Loading error={error} />
            ) : !sessions.length ? (
              <p>No matching local sessions.</p>
            ) : (
              sessions.map((s) => (
                <button
                  type="button"
                  aria-pressed={path === s.path}
                  key={s.path}
                  title={s.path}
                  onClick={() => {
                    pickPath(s.path);
                    fail("");
                  }}
                >
                  <strong>
                    {s.prompt_preview || s.project || s.session_id || s.source}
                  </strong>
                  <small>
                    {[s.project, s.model || s.source, date(s.modified_at)]
                      .filter(Boolean)
                      .join(" · ")}
                  </small>
                </button>
              ))
            )}
          </div>
        </>
      ) : (
        <button
          type="button"
          className="plain"
          onClick={() => {
            pickFile(undefined);
            fail("");
          }}
        >
          Use a local session
        </button>
      )}
      <div className="fields">
        <label>
          Benchmark
          <select
            aria-label="Benchmark"
            value={name}
            onChange={(e) => {
              choose(e.target.value);
              chooseCase("");
            }}
          >
            <option value="">Custom / trace only</option>
            {suites.map((s) => (
              <option key={s.name} value={s.name}>
                {suiteName(s.name)}
              </option>
            ))}
          </select>
        </label>
        {suite?.cases ? (
          <label>
            Case
            <select
              aria-label="Case"
              required
              value={caseID}
              onChange={(e) => chooseCase(e.target.value)}
            >
              <option value="">Choose case</option>
              {suite.cases.map((c) => (
                <option key={c.id}>{c.id}</option>
              ))}
            </select>
          </label>
        ) : (
          <label>
            Task ID
            <input name="case_id" placeholder="Use session ID" />
          </label>
        )}
      </div>
      {!name && (
        <label>
          Custom benchmark
          <input name="benchmark" placeholder="imported-sessions" />
        </label>
      )}
      {task?.checks.includes("tests_pass") ? (
        <small className="warm">
          Imports skip tests_pass because there is no live sandbox.{" "}
          {task.checks.length === 1 && "This case will be ungraded."}
        </small>
      ) : !suite?.cases ? (
        <small>
          Trace only. Select a benchmark with checks to include this run in
          standings.
        </small>
      ) : (
        task && <small>Checks · {task.checks.join(", ")}</small>
      )}
      <details>
        <summary>Session metadata and diff</summary>
        <div className="fields">
          {["model", "effort", "repo", "commit_sha"].map((k) => (
            <label key={k}>
              {k.replace("_", " ")}
              <input name={k} />
            </label>
          ))}
        </div>
        <label>
          Diff
          <textarea name="diff" rows={3} />
        </label>
      </details>
      {failure && (
        <p role="alert" className="bad">
          {failure}
        </p>
      )}
      <button
        className="primary"
        disabled={
          busy || (!file && !path) || (file && file.size > 25 * 1024 * 1024)
        }
      >
        <Upload size={16} />
        {busy
          ? "Importing…"
          : suite?.cases
            ? "Import & grade"
            : "Import session"}
      </button>
    </form>
  );
}
type Progress = {
  type: string;
  case_id?: string;
  status?: string;
  total: number;
  completed?: number;
  run_id: number;
  error?: string;
};
function Launch({ suites, initial, done }: Props) {
  const available = suites.filter((s) => s.file);
  const [name, set] = useState(
    available.find((s) => s.name === initial)?.name ||
      available.find((s) => s.name === "code-review")?.name ||
      available[0]?.name,
  );
  const [busy, start] = useState(false);
  const [error, fail] = useState("");
  const [stream, listen] = useState("");
  const [results, record] = useState<Record<string, string>>({});
  const [id, finish] = useState(0);
  const suite = available.find((s) => s.name === name);
  useEffect(() => {
    if (!stream) return;
    const events = new EventSource(stream);
    const receive = (event: MessageEvent) => {
      const progress: Progress = JSON.parse(event.data);
      const caseID = progress.case_id;
      if (caseID)
        record((old) => ({ ...old, [caseID]: progress.status || "Running" }));
      if (progress.type === "run_completed") {
        finish(progress.run_id);
        events.close();
      }
      if (progress.type === "run_error") {
        fail(progress.error || "Run failed");
        events.close();
      }
    };
    for (const type of [
      "case_started",
      "case_completed",
      "run_error",
      "run_completed",
    ])
      events.addEventListener(type, receive as EventListener);
    events.onerror = () => {
      events.close();
      fail("Progress stream disconnected. Check run history for the result.");
    };
    return () => events.close();
  }, [stream]);
  async function launch() {
    start(true);
    fail("");
    try {
      const result = await request<{ stream_url: string }>("runs", "POST", {
        runner: "mock",
        suite: suite?.file,
        concurrency: 2,
      });
      listen(result.stream_url);
    } catch (e) {
      fail((e as Error).message);
      start(false);
    }
  }
  const completed = Object.values(results).filter(
    (x) => x !== "Running",
  ).length;
  return (
    <div className="launch">
      <label>
        Benchmark
        <select
          aria-label="Benchmark"
          disabled={busy}
          value={name}
          onChange={(e) => set(e.target.value)}
        >
          {available.map((s) => (
            <option value={s.name} key={s.name}>
              {suiteName(s.name)}
            </option>
          ))}
        </select>
      </label>
      {suite ? (
        <>
          <p>{suite.description}</p>
          <small>Mock runner · {suite.case_count} cases · No model calls</small>
          {suite.cases?.some((c) => c.checks.includes("tests_pass")) && (
            <p className="warm">
              This suite executes local test commands in a temporary directory.
              Only run trusted suites.
            </p>
          )}
          {busy ? (
            <>
              <progress max={suite.case_count} value={completed} />
              <p role="status">
                {completed} of {suite.case_count} complete
              </p>
              {Object.entries(results).map(([key, value]) => (
                <div className="line" key={key}>
                  {key}
                  {value === "Running" ? value : <Status status={value} />}
                </div>
              ))}
              {id ? (
                <button className="primary" onClick={() => done(id)}>
                  View run #{id}
                </button>
              ) : (
                <small>Closing this window leaves the run in progress.</small>
              )}
            </>
          ) : (
            <button className="primary" onClick={launch}>
              <Play size={15} />
              Start mock run
            </button>
          )}
        </>
      ) : (
        <p>No runnable YAML suites found.</p>
      )}
      {error && (
        <p className="bad" role="alert">
          {error}
        </p>
      )}
    </div>
  );
}
