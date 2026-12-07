// @category AC100
// Read-only reverse references, including indirect callback/table registrations.
import ghidra.app.script.GhidraScript;
import ghidra.program.model.listing.Function;
import ghidra.program.model.symbol.Reference;
import java.nio.file.*;
import java.util.*;

public class ExportAddressReferences extends GhidraScript {
    public void run() throws Exception {
        String[] args = getScriptArgs();
        List<String> rows = new ArrayList<>();
        for (int index = 1; index < args.length; index++) {
            var address = toAddr(Long.parseUnsignedLong(args[index], 16));
            for (Reference reference : getReferencesTo(address)) {
                Function function = getFunctionContaining(reference.getFromAddress());
                rows.add(address + "\t" + reference.getFromAddress() + "\t" +
                    reference.getReferenceType() + "\t" +
                    (function == null ? "data" : function.getEntryPoint() + " " + function.getName()));
            }
        }
        Collections.sort(rows);
        Files.write(Paths.get(args[0]), rows);
        println("Exported " + rows.size() + " references");
    }
}
