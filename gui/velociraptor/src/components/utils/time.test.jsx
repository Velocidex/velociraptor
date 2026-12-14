import {expect, jest, test} from "@jest/globals";
import React from "react";
import {render} from "@testing-library/react";

const UserConfig = React.createContext({traits: {}});
const childrenOnly = ({children}) => children;
jest.unstable_mockModule("./time.css", () => ({}));
jest.unstable_mockModule("../core/user.jsx", () => ({default: UserConfig}));
jest.unstable_mockModule("../i8n/i8n.jsx", () => ({default: () => ""}));
jest.unstable_mockModule("../widgets/tooltip.jsx", () => ({default: childrenOnly}));
jest.unstable_mockModule("./context.jsx", () => ({
    default: ({children, value}) => <span data-menu-value={value}>{children}</span>
}));
jest.unstable_mockModule("./json.jsx", () => ({default: childrenOnly}));

const {default: VeloTimestamp} = await import("./time.jsx");
const {default: VeloValueRenderer} = await import("./value.jsx");
const zeroTime = "0001-01-01T00:00:00Z";

test.each(["UTC", "Europe/Berlin"])("hides unset times before formatting in %s", timezone => {
    const {container} = render(
        <UserConfig.Provider value={{traits: {timezone}}}>
            <VeloTimestamp iso={zeroTime} />
            <VeloValueRenderer value={zeroTime} />
        </UserConfig.Provider>
    );
    expect(container.textContent).toBe("");
    expect(container.querySelector("[data-menu-value]").getAttribute("data-menu-value")).toBe(zeroTime);
});

test.each(["1970-01-01T00:00:00Z", "0001-01-01T00:00:01Z", "EndTime: " + zeroTime])(
    "preserves %s", value => {
        const {container} = render(<VeloValueRenderer value={value} />);
        expect(container.textContent).toBe(value);
    }
);
