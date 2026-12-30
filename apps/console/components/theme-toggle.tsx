"use client";

import { Moon, Sun } from "lucide-react";

/** The class on <html> is the state; CSS shows the matching icon. */
export function ThemeToggle({ className }: { className: string }) {
  function toggle() {
    const root = document.documentElement;
    const next = root.classList.contains("light") ? "dark" : "light";
    root.classList.remove("light", "dark");
    root.classList.add(next);
    try {
      localStorage.setItem("aethergate-theme", next);
    } catch {
      // Storage can be blocked; the choice then lasts until reload.
    }
  }

  return (
    <button type="button" onClick={toggle} className={className}>
      <Moon size={16} className="[.light_&]:hidden" />
      <Sun size={16} className="hidden [.light_&]:block" />
      Theme
      <span className="ml-auto text-slate-500 [.light_&]:hidden">Dark</span>
      <span className="ml-auto hidden text-slate-500 [.light_&]:block">Light</span>
    </button>
  );
}
