import type { Metadata } from "next";
import "./globals.css";

export const metadata: Metadata = {
  title: "sync-engine",
  description: "A from-scratch CRDT-based real-time collaborative document sync engine.",
};

export default function RootLayout({
  children,
}: Readonly<{
  children: React.ReactNode;
}>) {
  return (
    <html lang="en">
      <body>{children}</body>
    </html>
  );
}
