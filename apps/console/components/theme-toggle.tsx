"use client";

import { Moon, Sun } from "lucide-react";

/** The class on <html> is the state; CSS shows the matching icon. */
export function ThemeToggle() {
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
    <button type="button" onClick={toggle} aria-label="切换深色或浅色" className="rounded-lg p-2 text-slate-500 transition hover:bg-veil/5 hover:text-slate-200">
      <Sun size={18} className="[.light_&]:hidden" />
      <Moon size={18} className="hidden [.light_&]:block" />
    </button>
  );
}
