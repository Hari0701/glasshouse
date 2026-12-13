import type { Metadata } from "next";

export const metadata: Metadata = {
  title: "GlasshouseDB",
  description: "A SQL editor and explain-trace viewer for the GlasshouseDB database.",
};

export default function RootLayout({ children }: { children: React.ReactNode }) {
  return (
    <html lang="en">
      <body
        style={{
          margin: 0,
          fontFamily:
            "ui-monospace, SFMono-Regular, Menlo, Consolas, monospace",
          background: "#0b0d12",
          color: "#e6e6e6",
        }}
      >
        {children}
      </body>
    </html>
  );
}
