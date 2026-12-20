import { describe, expect, it } from "vitest";
import { screen, waitFor } from "@testing-library/react";
import { item } from "./__fixtures__";
import { makeServer, posts, renderApprovals, wide } from "./harness";

const queue = () => [item("mail-single", { n: 1 }), item("mail-cc-bcc", { n: 2 }), item("mail-semantic", { n: 3 })];
const reviewing = () => screen.queryByRole("dialog");

describe("bundle select link", () => {
  it("pre-selects exactly the listed ids and opens the review", async () => {
    wide(true);
    const srv = makeServer(queue());
    await renderApprovals(srv, "/approve/queue?select=apr_single,apr_ccbcc");
    await waitFor(() => expect(reviewing()).toBeTruthy());
    expect(screen.getByText("2 selected")).toBeTruthy();
    expect(srv.calls.some((c) => c.url.includes("select=apr_single%2Capr_ccbcc"))).toBe(true);
    expect(window.location.search).toBe("");
  });

  it("ignores unknown ids and says which are no longer pending", async () => {
    wide(true);
    const srv = makeServer(queue());
    srv.gone = ["apr_old"];
    await renderApprovals(srv, "/approve/queue?select=apr_single,nope,apr_old");
    await waitFor(() => expect(screen.getByText("1 selected")).toBeTruthy());
    expect(screen.getByText(/1 linked request is no longer pending/).textContent).toContain("apr_old");
    expect(screen.queryByText(/nope/)).toBeNull();
  });

  it("caps the selection at MaxBulk and never approves by itself", async () => {
    wide(true);
    const many = Array.from({ length: 30 }, (_, i) => item("mail-single", { n: i, id: `apr_${i}` } as never));
    const srv = makeServer(many);
    await renderApprovals(srv, "/approve/queue?select=" + many.map((m) => m.id).join(","));
    await waitFor(() => expect(screen.getByText("25 selected")).toBeTruthy());
    expect(posts(srv, "/begin")).toHaveLength(0);
    expect(posts(srv, "/finish")).toHaveLength(0);
  });
});
