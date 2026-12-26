
import React, { Component } from 'react';
import PropTypes from 'prop-types';

import Button from 'react-bootstrap/Button';
import T from '../i8n/i8n.jsx';
import moment from 'moment';
import 'moment-timezone';

import { runArtifact } from "../flows/utils.jsx";
import VeloTimestamp from "../utils/time.jsx";


export default class DeleteTimelineRanges extends Component {
    static propTypes = {
        client_id: PropTypes.string,
        start_time: PropTypes.object,
        end_time: PropTypes.object,
        onClose: PropTypes.func.isRequired,
        artifact: PropTypes.string,
    }

    dialog_ref = React.createRef();
    close_button_ref = React.createRef();

    componentDidMount() {
        this.dialog = this.dialog_ref.current;
        if (!this.dialog) {
            return;
        }
        this.dialog.addEventListener("close", this.handle_close);
        if (typeof this.dialog.showModal === "function") {
            this.dialog.showModal();
        } else {
            this.dialog.setAttribute("open", "");
        }
        // A destructive confirmation starts with focus on the safe
        // action (Close).
        if (this.close_button_ref.current) {
            this.close_button_ref.current.focus();
        }
    }

    componentWillUnmount() {
        if (this.dialog) {
            this.dialog.removeEventListener("close", this.handle_close);
        }
    }

    // The browser fires close for the Close button, Escape, the back
    // gesture and our own close_dialog() call.
    handle_close = () => {
        this.props.onClose();
    }

    close_dialog = (value) => {
        if (this.dialog && this.dialog.open) {
            this.dialog.close(value);
        } else {
            this.props.onClose();
        }
    }

    deleteData = () => {
        let start_time = moment(this.props.start_time).format();
        let end_time = moment(this.props.end_time).format();

        runArtifact("server",
                    "Server.Utils.DeleteEvents",
                    {
                        Artifact: this.props.artifact,
                        ClientId: this.props.client_id,
                        StartTime: start_time,
                        EndTime: end_time,
                        ReallyDoIt: "Y",
                    }, ()=>{
                        // When we are done we can close the window.
                        this.close_dialog("delete");
                    });
    }

    render() {
        let start_time = moment(this.props.start_time).format();
        let end_time = moment(this.props.end_time).format();

        return (
            <dialog ref={this.dialog_ref}
                    className="velo-dialog"
                    aria-labelledby="delete-events-title">
              <div className="modal-header">
                <h1 className="modal-title h4" id="delete-events-title">
                  {T("Delete Events")}
                </h1>
                <button type="button"
                        className="btn-close"
                        aria-label={T("Close")}
                        onClick={()=>this.close_dialog("cancel")}/>
              </div>
              <div className="modal-body">
                <h2 className="h5">{T("Delete Time Range")}</h2>

                {T("Are you sure you want to delete all logs within the time range?")}

                <div>
                  <VeloTimestamp iso={start_time}/> -
                  <VeloTimestamp iso={end_time}/>
                </div>
              </div>
              <div className="modal-footer">
                <Button ref={this.close_button_ref}
                        variant="secondary"
                        onClick={()=>this.close_dialog("cancel")}>
                  {T("Close")}
                </Button>
                <Button variant="primary"
                        onClick={this.deleteData}>
                  {T("Kill it!")}
                </Button>
              </div>
            </dialog>
        );
    }
}
