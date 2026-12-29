import type { Metadata } from "next";
import type { ReactNode } from "react";

import "./globals.css";

export const metadata: Metadata = {
  title: {
    default: "AetherGate Console",
    template: "%s · AetherGate",
  },
  description: "Enterprise AI gateway, governance, and usage intelligence console.",
};

// Runs before first paint so a light-mode user never sees a dark flash.
const restoreTheme = `try{if(localStorage.getItem("aethergate-theme")==="light"){document.documentElement.classList.replace("dark","light")}}catch(e){}`;

export default function RootLayout({ children }: Readonly<{ children: ReactNode }>) {
  return (
    <html lang="zh-CN" className="dark" suppressHydrationWarning>
      <head>
        <script dangerouslySetInnerHTML={{ __html: restoreTheme }} />
      </head>
      <body className="bg-background text-foreground antialiased">{children}</body>
    </html>
  );
}

