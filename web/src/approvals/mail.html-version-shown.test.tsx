import { describe, expect, it } from "vitest";
import { render, screen } from "@testing-library/react";
import { MailBody } from "./ViewBody";
import type { Mail } from "./types";

const base = { from: "me@example.com", to: [], subject: "Hi", body: "Hello", rfc822_sha256: "x" } as unknown as Mail;

describe("HTML version in the approval", () => {
  it("shows the extracted text, the mismatch flag and each link warning", () => {
    const mail = { ...base, html: true, extracted: "Wire the funds", text_mismatch: true, link_warnings: ["link text shows bank.example.com but the link goes to evil.example"] };
    render(<MailBody mail={mail} />);
    expect(screen.getByLabelText("Message body").textContent).toBe("Hello");
    expect(screen.getByLabelText("Text extracted from the HTML version").textContent).toBe("Wire the funds");
    expect(screen.getByText(/say different things/)).toBeTruthy();
    expect(screen.getByText(/the link goes to evil\.example/)).toBeTruthy();
  });

  it("shows nothing extra for a plain-text message", () => {
    render(<MailBody mail={base} />);
    expect(screen.queryByLabelText("Text extracted from the HTML version")).toBeNull();
    expect(screen.queryByText(/say different things/)).toBeNull();
  });
});
