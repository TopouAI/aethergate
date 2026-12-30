"use client";

import { Button } from "@heroui/react";
import {
  Bell,
  ChevronDown,
  CircleHelp,
  Menu,
  PanelLeftClose,
  Search,
  Sparkles,
  X,
} from "lucide-react";
import Link from "next/link";
import { usePathname } from "next/navigation";
import type { ReactNode } from "react";
import { useMemo, useState } from "react";

import { AccountMenu } from "@/components/account/account-menu";
import { getNavigationItem, mayOpen, navigationGroups, navigationItems, type NavigationItem } from "@/lib/navigation";
import { useSession } from "@/lib/session";

type AppShellProps = {
  children: ReactNode;
};

function isActive(item: NavigationItem, pathname: string) {
  return pathname === item.href || pathname.startsWith(`${item.href}/`);
}

export function AppShell({ children }: AppShellProps) {
  const pathname = usePathname();
  const [mobileOpen, setMobileOpen] = useState(false);
  const [collapsed, setCollapsed] = useState(false);
  const { user, permissions } = useSession();
  const current = useMemo(() => getNavigationItem(pathname), [pathname]);
  const groups = useMemo(() => navigationGroups
    .map((group) => ({ ...group, items: group.items.filter((item) => !item.more && mayOpen(item, permissions)) }))
    .filter((group) => group.items.length > 0), [permissions]);
  const moreItems = useMemo(() => navigationItems.filter((item) => item.more && mayOpen(item, permissions)), [permissions]);

  // One group is open at a time, starting with the one that holds this page.
  const currentGroup = groups.find((group) => group.items.some((item) => isActive(item, pathname)))?.name;
  const [openGroup, setOpenGroup] = useState<string | undefined>(currentGroup ?? groups[0]?.name);
  const [shownPath, setShownPath] = useState(pathname);
  if (shownPath !== pathname) {
    setShownPath(pathname);
    if (currentGroup) setOpenGroup(currentGroup);
  }
  const foldable = groups.length > 1;
  const tenant = user.organizationName ?? "TopoAI";

  const sidebar = (
    <div className="flex h-full flex-col">
      <div className="flex h-16 items-center gap-3 border-b border-veil/8 px-4">
        <div className="relative flex size-9 shrink-0 items-center justify-center rounded-xl bg-brand-gradient shadow-brand">
          <Sparkles size={18} className="text-white" />
          <span className="absolute -right-0.5 -bottom-0.5 size-2.5 rounded-full border-2 border-panel bg-emerald-400" />
        </div>
        {!collapsed && (
          <div className="min-w-0">
            <p className="truncate text-sm font-semibold tracking-[0.01em] text-heading">AetherGate</p>
            <p className="truncate text-[11px] text-slate-500">Enterprise Console</p>
          </div>
        )}
        <button
          type="button"
          aria-label="关闭移动导航"
          className="ml-auto rounded-lg p-2 text-slate-400 transition hover:bg-veil/5 hover:text-heading lg:hidden"
          onClick={() => setMobileOpen(false)}
        >
          <X size={18} />
        </button>
      </div>

      <div className="px-3 pt-3">
        <div className="flex w-full items-center gap-3 rounded-xl border border-veil/8 bg-veil/[0.025] px-3 py-2.5">
          <span className="flex size-7 shrink-0 items-center justify-center rounded-lg bg-brand-400/12 text-xs font-semibold text-brand-300 uppercase">{tenant.slice(0, 1)}</span>
          {!collapsed && (
            <span className="min-w-0 flex-1">
              <span className="block truncate text-xs font-medium text-slate-200">{tenant}</span>
              <span className="block truncate text-[10px] text-slate-500">{user.organizationId ? "Customer account" : "Platform staff"}</span>
            </span>
          )}
        </div>
      </div>

      <nav className="flex-1 overflow-y-auto px-3 py-4" aria-label="主导航">
        <div className="flex flex-col gap-1">
          {groups.map(({ name, icon: GroupIcon, items }) => {
            const open = !foldable || openGroup === name;
            if (collapsed && foldable) {
              return (
                <button key={name} type="button" aria-label={name} title={name} onClick={() => { setOpenGroup(name); setCollapsed(false); }}
                  className={`flex justify-center rounded-lg px-2.5 py-2.5 transition ${name === currentGroup ? "bg-brand-400/10 text-brand-300" : "text-slate-500 hover:bg-veil/[0.035] hover:text-slate-300"}`}>
                  <GroupIcon size={16} />
                </button>
              );
            }
            const links = items.map((item) => {
              const active = isActive(item, pathname);
              const Icon = item.icon;
              return (
                <Link
                  key={item.href}
                  href={item.href}
                  title={collapsed ? item.name : undefined}
                  aria-current={active ? "page" : undefined}
                  onClick={() => setMobileOpen(false)}
                  className={`group flex items-center gap-3 rounded-lg px-2.5 py-2 text-[13px] transition ${collapsed ? "justify-center" : ""} ${
                    active
                      ? "bg-brand-400/10 text-brand-300"
                      : "text-slate-400 hover:bg-veil/[0.035] hover:text-slate-100"
                  }`}
                >
                  <Icon size={16} strokeWidth={1.7} className={`shrink-0 ${active ? "" : "text-slate-500 group-hover:text-slate-300"}`} />
                  {!collapsed && <span className="truncate">{item.name}</span>}
                </Link>
              );
            });
            return (
              <div key={name}>
                {foldable ? (
                  <button type="button" aria-expanded={open} onClick={() => setOpenGroup(open ? undefined : name)}
                    className={`flex w-full items-center rounded-lg px-2.5 py-2 transition hover:bg-veil/[0.035] hover:text-slate-200 ${open || name === currentGroup ? "text-slate-300" : "text-slate-500"}`}>
                    <span className="text-xs">{name}</span>
                    <ChevronDown size={14} className={`ml-auto transition-transform ${open ? "" : "-rotate-90"}`} />
                  </button>
                ) : !collapsed && <p className="px-2.5 pb-2 text-xs text-slate-500">{name}</p>}
                {open && <div className={`flex flex-col gap-0.5 ${foldable ? "pb-3" : ""}`}>{links}</div>}
              </div>
            );
          })}
        </div>
      </nav>

      <div className="border-t border-veil/8 p-3">
        <AccountMenu collapsed={collapsed} items={moreItems} onNavigate={() => setMobileOpen(false)} />
      </div>
    </div>
  );

  return (
    <div className="min-h-screen bg-transparent">
      {mobileOpen && (
        <button
          type="button"
          aria-label="关闭导航遮罩"
          className="fixed inset-0 z-40 bg-black/70 backdrop-blur-sm lg:hidden"
          onClick={() => setMobileOpen(false)}
        />
      )}

      <aside
        className={`fixed inset-y-0 left-0 z-50 border-r border-veil/8 bg-panel/96 shadow-2xl shadow-(color:--ag-sidebar-shadow) backdrop-blur-2xl transition-[width,transform] duration-300 ${
          collapsed ? "w-[76px]" : "w-[248px]"
        } ${mobileOpen ? "translate-x-0" : "-translate-x-full lg:translate-x-0"}`}
      >
        {sidebar}
      </aside>

      <div className={`min-h-screen transition-[padding] duration-300 ${collapsed ? "lg:pl-[76px]" : "lg:pl-[248px]"}`}>
        <header className="sticky top-0 z-30 flex h-16 items-center gap-3 border-b border-veil/8 bg-page/78 px-4 backdrop-blur-2xl sm:px-6">
          <button
            type="button"
            aria-label="打开导航"
            className="rounded-lg p-2 text-slate-400 transition hover:bg-veil/5 hover:text-heading lg:hidden"
            onClick={() => setMobileOpen(true)}
          >
            <Menu size={19} />
          </button>
          <button
            type="button"
            aria-label={collapsed ? "展开导航" : "收起导航"}
            className="hidden rounded-lg p-2 text-slate-500 transition hover:bg-veil/5 hover:text-heading lg:block"
            onClick={() => setCollapsed((value) => !value)}
          >
            <PanelLeftClose size={18} className={collapsed ? "rotate-180 transition" : "transition"} />
          </button>

          <div className="min-w-0">
            <p className="truncate text-sm font-medium text-slate-100">{current?.name ?? "AetherGate"}</p>
            <p className="hidden truncate text-[11px] text-slate-500 md:block">{current?.description ?? "Enterprise AI control plane"}</p>
          </div>

          <div className="ml-auto flex items-center gap-1.5">
            <Button variant="tertiary" className="hidden h-9 min-w-52 justify-start gap-2 border border-veil/8 bg-veil/[0.025] px-3 text-xs text-slate-500 xl:flex">
              <Search size={14} />
              Search anything
              <span className="ml-auto rounded border border-veil/10 px-1.5 py-0.5 font-mono text-[9px] text-slate-600">⌘K</span>
            </Button>
            <button type="button" aria-label="帮助" className="rounded-lg p-2 text-slate-500 transition hover:bg-veil/5 hover:text-slate-200">
              <CircleHelp size={18} />
            </button>
            <button type="button" aria-label="通知" className="relative rounded-lg p-2 text-slate-500 transition hover:bg-veil/5 hover:text-slate-200">
              <Bell size={18} />
              <span className="absolute top-1.5 right-1.5 size-1.5 rounded-full bg-brand-400 ring-2 ring-page" />
            </button>
          </div>
        </header>

        <main className="surface-grid min-h-[calc(100vh-4rem)] px-4 py-5 sm:px-6 lg:px-8 lg:py-7">
          {mayOpen(current, permissions) ? children : (
            <div className="glass-panel mx-auto mt-16 max-w-md rounded-2xl p-6 text-sm text-slate-300">
              <h1 className="text-base font-semibold text-heading">You do not have access to this page</h1>
              <p className="mt-2 leading-6 text-slate-400">Ask your administrator if you need it.</p>
            </div>
          )}
        </main>
      </div>
    </div>
  );
}

