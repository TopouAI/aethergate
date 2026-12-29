"use client";

import { QRCodeSVG } from "qrcode.react";
import { useEffect, useState, type FormEvent } from "react";

import { FormError, SubmitButton, TextField } from "@/components/account/form";
import { ControlPlaneError, getEnrollment, login, logout, verifyMFA } from "@/lib/control-plane";
import type { Session } from "@/types/identity";

type Step = "password" | Session["stage"];

export function LoginForm({ initialStage }: { initialStage: Step }) {
  const [step, setStep] = useState<Step>(initialStage);
  const [enrollment, setEnrollment] = useState<{ secret: string; uri: string } | null>(null);
  const [error, setError] = useState("");
  const [busy, setBusy] = useState(false);

  useEffect(() => {
    if (step !== "enroll_mfa") return;
    let active = true;
    getEnrollment().then(({ data }) => { if (active) setEnrollment(data); }, () => { if (active) { setStep("password"); setError("Sign in again."); } });
    return () => { active = false; };
  }, [step]);

  async function submit(event: FormEvent<HTMLFormElement>) {
    event.preventDefault();
    const form = new FormData(event.currentTarget);
    setBusy(true);
    setError("");
    try {
      const { data } = step === "password"
        ? await login(String(form.get("email")), String(form.get("password")))
        : await verifyMFA(String(form.get("code")));
      if (data.stage === "full") {
        window.location.assign("/"); // a full load, so nothing of an earlier account stays in memory
        return;
      }
      setStep(data.stage);
    } catch (failure) {
      if (failure instanceof ControlPlaneError && failure.code === "unauthorized") setStep("password");
      setError(failure instanceof ControlPlaneError ? failure.message : "The server did not answer. Try again.");
    }
    setBusy(false);
  }

  async function restart() {
    await logout().catch(() => undefined);
    setEnrollment(null);
    setError("");
    setStep("password");
  }

  if (step === "password") {
    return (
      <form key="password" onSubmit={submit} className="space-y-4">
        <h1 className="text-lg font-semibold text-heading">Sign in</h1>
        <TextField label="E-mail" name="email" type="email" autoComplete="username" autoFocus />
        <TextField label="Password" name="password" type="password" autoComplete="current-password" />
        <FormError message={error} />
        <SubmitButton busy={busy}>{busy ? "Signing in..." : "Sign in"}</SubmitButton>
        <p className="text-xs leading-5 text-slate-500">Forgot your password? Ask your administrator for a new link.</p>
      </form>
    );
  }
  return (
    <form key="code" onSubmit={submit} className="space-y-4">
      <h1 className="text-lg font-semibold text-heading">{step === "enroll_mfa" ? "Set up your authenticator app" : "Enter your code"}</h1>
      {step === "enroll_mfa" && (
        <>
          <p className="text-xs leading-5 text-slate-400">Your role needs a second step. Scan this with Microsoft Authenticator, Google Authenticator or a similar app.</p>
          <div className="flex min-h-48 items-center justify-center rounded-xl bg-white p-4">
            {enrollment && <QRCodeSVG value={enrollment.uri} size={168} title="Authenticator QR code" />}
          </div>
          {enrollment && <p className="text-xs leading-5 text-slate-400">No camera? Enter this key: <code className="font-mono break-all text-slate-200">{enrollment.secret}</code></p>}
        </>
      )}
      <TextField label="6-digit code" name="code" inputMode="numeric" autoComplete="one-time-code" pattern="[0-9 ]{6,7}" maxLength={7} autoFocus />
      <FormError message={error} />
      <SubmitButton busy={busy}>{busy ? "Checking..." : "Continue"}</SubmitButton>
      <button type="button" onClick={restart} className="w-full text-slate-400 hover:text-slate-200"><span className="text-xs">Use another account</span></button>
    </form>
  );
}
