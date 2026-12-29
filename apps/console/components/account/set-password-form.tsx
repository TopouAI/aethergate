"use client";

import Link from "next/link";
import { useState, type FormEvent } from "react";

import { FormError, SubmitButton, TextField } from "@/components/account/form";
import { ControlPlaneError, setPassword } from "@/lib/control-plane";

export function SetPasswordForm() {
  const [error, setError] = useState("");
  const [busy, setBusy] = useState(false);
  const [done, setDone] = useState(false);

  async function submit(event: FormEvent<HTMLFormElement>) {
    event.preventDefault();
    const form = new FormData(event.currentTarget);
    const password = String(form.get("password"));
    if (password !== form.get("repeat")) {
      setError("The two passwords are different.");
      return;
    }
    setBusy(true);
    setError("");
    try {
      // The token is in the fragment, which browsers never send to a server.
      await setPassword(window.location.hash.slice(1), password);
      window.history.replaceState(null, "", "/set-password");
      setDone(true);
    } catch (failure) {
      setError(failure instanceof ControlPlaneError ? failure.message : "The server did not answer. Try again.");
    }
    setBusy(false);
  }

  if (done) {
    return (
      <div className="space-y-4">
        <h1 className="text-lg font-semibold text-heading">Password saved</h1>
        <Link href="/login" className="flex h-10 w-full items-center justify-center rounded-xl bg-brand-500 text-sm font-medium text-white hover:bg-brand-600">Sign in</Link>
      </div>
    );
  }
  return (
    <form onSubmit={submit} className="space-y-4">
      <h1 className="text-lg font-semibold text-heading">Set your password</h1>
      <TextField label="New password (at least 12 characters)" name="password" type="password" autoComplete="new-password" minLength={12} maxLength={128} autoFocus />
      <TextField label="Repeat the password" name="repeat" type="password" autoComplete="new-password" />
      <FormError message={error} />
      <SubmitButton busy={busy}>{busy ? "Saving..." : "Save password"}</SubmitButton>
    </form>
  );
}
