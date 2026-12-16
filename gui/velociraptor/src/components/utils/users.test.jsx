import {expect, jest, test} from "@jest/globals";
import React from "react";
import {render, fireEvent, waitFor} from "@testing-library/react";

const getUsers = jest.fn(() => Promise.resolve({data: {}}));
jest.unstable_mockModule("./users.css", () => ({}));
jest.unstable_mockModule("../i8n/i8n.jsx", () => ({default: x => x}));
jest.unstable_mockModule("../core/api-service.jsx", () => ({
    default: {get: getUsers},
}));

const unwrapDefault = async specifier => {
    const mod = await import(specifier);
    return {default: mod.default.default || mod.default};
};
const select = await unwrapDefault("react-select");
const creatable = await unwrapDefault("react-select/creatable");
jest.unstable_mockModule("react-select", () => select);
jest.unstable_mockModule("react-select/creatable", () => creatable);

const {default: UserForm} = await import("./users.jsx");

const typeAndEnter = (container, text) => {
    const input = container.querySelector("input");
    fireEvent.focus(input);
    fireEvent.change(input, {target: {value: text}});
    fireEvent.keyDown(input, {key: "Enter", keyCode: 13});
};

test("accepts typed collaborators when allowFreeText is set and no users are listed", async () => {
    const onChange = jest.fn();
    const {container} = render(
        <UserForm allowFreeText value={[]} onChange={onChange} />);
    await waitFor(() => expect(getUsers).toHaveBeenCalled());

    typeAndEnter(container, "someone@example.com");

    expect(onChange).toHaveBeenCalledTimes(1);
    expect(onChange).toHaveBeenCalledWith(["someone@example.com"]);
});

test("ignores typed text by default when no users are listed", async () => {
    const onChange = jest.fn();
    const {container} = render(<UserForm value={[]} onChange={onChange} />);
    await waitFor(() => expect(getUsers).toHaveBeenCalled());

    typeAndEnter(container, "someone@example.com");

    expect(onChange).not.toHaveBeenCalled();
});
