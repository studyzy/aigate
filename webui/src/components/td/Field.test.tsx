const ORIGINAL_NODE_ENV = vi.hoisted(() => {
  const original = process.env.NODE_ENV;
  process.env.NODE_ENV = "development";
  return original;
});
import "@testing-library/jest-dom/vitest";
import { cleanup, render, screen } from "@testing-library/react";
import { Input, Select, Textarea } from "tdesign-react";
import { afterAll, afterEach, describe, expect, it, vi } from "vitest";
import { Field, GroupField } from "./Field";
import { CheckboxField } from "./CheckboxField";

afterAll(() => { process.env.NODE_ENV = ORIGINAL_NODE_ENV; });
afterEach(() => cleanup());

describe("Field and CheckboxField", () => {
  it("associates label with inner native input/textarea of TDesign controls", () => {
    render(
      <>
        <Field label="API URL"><Input /></Field>
        <Field label="Kind"><Select options={[{ label: "A", value: "a" }]} /></Field>
        <Field label="Notes"><Textarea /></Field>
      </>,
    );
    expect(screen.getByLabelText("API URL")).toBeInstanceOf(HTMLInputElement);
    expect(screen.getByLabelText("Kind")).toBeInstanceOf(HTMLInputElement);
    expect(screen.getByLabelText("Notes")).toBeInstanceOf(HTMLTextAreaElement);
  });

  it("GroupField exposes group role and CheckboxField does not nest labels", () => {
    const onChange = vi.fn();
    const { container } = render(
      <>
        <GroupField label="Window"><Input /><Input /></GroupField>
        <CheckboxField
          label="Enabled"
          checked={true}
          onChange={onChange}
          hint="hint text"
          testId="enabled-field"
          className="extra-class"
          ariaLabel="Enabled field"
        />
      </>,
    );
    expect(screen.getByRole("group", { name: "Window" })).toBeInTheDocument();
    expect(container.querySelector("label label")).toBeNull();
    expect(screen.getByRole("checkbox", { name: "Enabled" })).toBeChecked();
    const field = screen.getByTestId("enabled-field");
    expect(field).toHaveClass("extra-class");
    expect(field).toHaveAttribute("aria-label", "Enabled field");
    // 只保留 TDesign Checkbox 自身的一个 label，不能再包第二个 label
    expect(field.querySelectorAll("label")).toHaveLength(1);
    expect(field.querySelector("label input[type=checkbox]")).not.toBeNull();
  });
});
