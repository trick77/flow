import { fireEvent, render, screen, within } from "@testing-library/react";

import type { McpServerState } from "../contract/events.gen";
import { McpChip } from "./McpChip";

const flow: McpServerState = {
  name: "flow",
  status: "connected",
  central: false,
};

const chip = () => screen.getByRole("button", { name: /^MCP servers:/ });

describe("McpChip", () => {
  it("counts the servers besides flow", () => {
    render(
      <McpChip
        servers={[
          flow,
          { name: "github", status: "connected", central: true },
          { name: "notes", status: "pending", central: false },
        ]}
      />,
    );
    expect(chip()).toHaveAccessibleName("MCP servers: 1 of 2 connected");
    expect(chip()).toHaveTextContent("MCP1/2");
    expect(chip()).not.toHaveClass("tone-failed");
  });

  it("shows no chip without a report or with flow alone", () => {
    const { container, rerender } = render(<McpChip />);
    expect(container).toBeEmptyDOMElement();
    rerender(<McpChip servers={[]} />);
    expect(container).toBeEmptyDOMElement();
    rerender(<McpChip servers={[flow]} />);
    expect(container).toBeEmptyDOMElement();
  });

  it("is green when all are connected", () => {
    render(
      <McpChip
        servers={[flow, { name: "github", status: "connected", central: true }]}
      />,
    );
    expect(chip()).toHaveClass("tone-warm");
  });

  it.each(["failed", "needs-auth"] as const)("is red with %s", (status) => {
    render(
      <McpChip
        servers={[
          flow,
          { name: "github", status: "connected", central: true },
          { name: "linear", status, central: true },
        ]}
      />,
    );
    expect(chip()).toHaveClass("tone-failed");
  });

  it("is not red when flow alone failed", () => {
    render(
      <McpChip
        servers={[
          { ...flow, status: "failed" },
          { name: "github", status: "connected", central: true },
        ]}
      />,
    );
    expect(chip()).not.toHaveClass("tone-failed");
  });

  it("lists each server sorted, Escape closes and refocuses the chip", () => {
    render(
      <McpChip
        servers={[
          flow,
          {
            name: "local-notes",
            status: "failed",
            central: false,
            error: "connect ECONNREFUSED 127.0.0.1:9000",
          },
          {
            name: "github",
            status: "connected",
            central: true,
            tools: 1234,
          },
          { name: "linear", status: "needs-auth", central: true, tools: 1 },
        ]}
      />,
    );
    fireEvent.click(chip());
    expect(chip()).toHaveAttribute("aria-expanded", "true");
    const pop = screen.getByRole("dialog", {
      name: "MCP servers in this session",
    });
    const rows = within(pop).getAllByRole("listitem");
    expect(rows).toHaveLength(3);
    expect(rows[0]).toHaveTextContent("github");
    expect(rows[0]).toHaveTextContent("central");
    expect(rows[0]).toHaveTextContent("Connected");
    expect(rows[0]).toHaveTextContent("1'234 tools");
    expect(rows[1]).toHaveTextContent("linear");
    expect(rows[1]).toHaveTextContent("Needs sign-in");
    expect(rows[1]).toHaveTextContent("1 tool");
    expect(rows[2]).toHaveTextContent("local-notes");
    expect(rows[2]).not.toHaveTextContent("central");
    expect(rows[2]).toHaveTextContent("Failed");
    expect(rows[2]).toHaveTextContent("connect ECONNREFUSED 127.0.0.1:9000");

    chip().focus();
    fireEvent.keyDown(chip(), { key: "Escape" });
    expect(screen.queryByRole("dialog")).toBeNull();
    expect(chip()).toHaveFocus();
  });
});
