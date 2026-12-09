import { describe, expect, it } from "vitest";
import { screen, within } from "@testing-library/react";
import { copy, item } from "./__fixtures__";
import { makeServer, renderApprovals, wide } from "./harness";

// A request addressed only through Cc or Bcc arrives with "to": null, and the
// workspace must still list every request.
describe("null lists from the server", () => {
  it("renders a queue holding a Cc-only draft beside others", async () => {
    wide(true);
    const ccOnly = copy(item("mail-cc-bcc", { n: 5 })) as unknown as { id: string; mail: { to: unknown; flags: unknown } };
    ccOnly.id = "apr_cconly";
    ccOnly.mail.to = null;
    ccOnly.mail.flags = null;
    const srv = makeServer([item("mail-single", { n: 1 }), ccOnly as never]);
    await renderApprovals(srv);
    expect(document.querySelector('li[data-id="apr_cconly"]')).toBeTruthy();
    expect(document.querySelector('li[data-id="apr_single"]')).toBeTruthy();
    const d = screen.getByRole("region", { name: "Request detail" });
    expect(within(d).getByText("carol@example.com")).toBeTruthy();
  });
});

describe("what approving also does", () => {
  it("shows message-wide warnings and the contacts a send will trust", async () => {
    wide(true);
    const v = copy(item("mail-single"));
    if (v.mail) {
      v.mail.flags = [{ flag: "many_recipients", text: "This message goes to many recipients." }];
      v.mail.trust_changes = [{ address: "bob@elsewhere.example", to: "trusted" }];
    }
    await renderApprovals(makeServer([v]));
    const d = screen.getByRole("region", { name: "Request detail" });
    expect(within(d).getByText(/This message goes to many recipients/)).toBeTruthy();
    const g = within(d).getByRole("group", { name: "Trusted after this" });
    expect(within(g).getByText("bob@elsewhere.example")).toBeTruthy();
  });
});

describe("trust change wording", () => {
  it("labels the trust change as proposed and says what it does", async () => {
    wide(true);
    const v = copy(item("mail-single"));
    if (v.mail) v.mail.trust_changes = [{ address: "bob@elsewhere.example", to: "trusted" }];
    await renderApprovals(makeServer([v]));
    const g = within(screen.getByRole("region", { name: "Request detail" })).getByRole("group", { name: "Trusted after this" });
    expect(within(g).getByText("becomes trusted")).toBeTruthy();
    expect(within(g).getByText(/no longer flagged as new\. Every send still needs your approval\./)).toBeTruthy();
  });
});
