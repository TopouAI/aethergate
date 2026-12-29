"use client";

export default function ErrorPage({ reset }: { reset: () => void }) {
  return (
    <main className="flex min-h-screen items-center justify-center p-6">
      <div className="glass-panel max-w-md rounded-2xl p-6 text-sm text-slate-300">
        <h1 className="text-base font-semibold text-heading">The Console cannot load this page</h1>
        <p className="mt-2 leading-6 text-slate-400">The API did not answer. Check that it is running, then try again.</p>
        <button type="button" onClick={reset} className="mt-4 h-9 rounded-xl bg-brand-500 px-4 text-white"><span className="text-xs font-medium">Try again</span></button>
      </div>
    </main>
  );
}
