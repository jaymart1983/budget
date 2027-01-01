package domain

import (
	"archive/zip"
	"bytes"
	"strings"
	"testing"
)

func buildTestZip(t *testing.T, files map[string]string) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	for name, content := range files {
		w, err := zw.Create(name)
		if err != nil {
			t.Fatalf("zip create %s: %v", name, err)
		}
		if _, err := w.Write([]byte(content)); err != nil {
			t.Fatalf("zip write %s: %v", name, err)
		}
	}
	if err := zw.Close(); err != nil {
		t.Fatalf("zip close: %v", err)
	}
	return buf.Bytes()
}

func TestExtractDOCXAndXLSXText(t *testing.T) {
	docxBytes := buildTestZip(t, map[string]string{
		"word/document.xml": `<?xml version="1.0" encoding="UTF-8"?>
<w:document xmlns:w="http://schemas.openxmlformats.org/wordprocessingml/2006/main">
  <w:body>
    <w:p><w:r><w:t>Annual Insurance Renewal</w:t></w:r></w:p>
    <w:p><w:r><w:t>Total Due: $1,240.00</w:t></w:r></w:p>
  </w:body>
</w:document>`,
	})
	docTxt, err := ExtractDOCXText(docxBytes)
	if err != nil {
		t.Fatalf("ExtractDOCXText error: %v", err)
	}
	if !strings.Contains(docTxt, "Annual Insurance Renewal") || !strings.Contains(docTxt, "$1,240.00") {
		t.Fatalf("unexpected docx text: %q", docTxt)
	}

	xlsxBytes := buildTestZip(t, map[string]string{
		"xl/sharedStrings.xml": `<?xml version="1.0" encoding="UTF-8"?>
<sst><si><t>Category</t></si><si><t>Groceries</t></si></sst>`,
		"xl/worksheets/sheet1.xml": `<?xml version="1.0" encoding="UTF-8"?>
<worksheet><sheetData>
  <row r="1"><c r="A1" t="s"><v>0</v></c><c r="B1"><v>1000</v></c></row>
  <row r="2"><c r="A2" t="s"><v>1</v></c><c r="B2"><v>250</v></c></row>
</sheetData></worksheet>`,
	})
	xlsxTxt, rows, err := ExtractXLSXText(xlsxBytes)
	if err != nil {
		t.Fatalf("ExtractXLSXText error: %v", err)
	}
	if rows != 2 || !strings.Contains(xlsxTxt, "Groceries | 250") {
		t.Fatalf("unexpected xlsx extract (rows=%d): %q", rows, xlsxTxt)
	}
}

func TestParseCSVAndOFXTransactions(t *testing.T) {
	csvRaw := []byte("Date,Description,Amount,Category\n2027-01-05,Sample Market,-128.45,Food & Groceries\n2027-01-06,Sample Utility,-92.10,Utilities\n")
	txs, _ := ParseCSVTransactions(csvRaw)
	if len(txs) != 2 || txs[0].Amount != -128.45 || txs[0].Title != "Sample Market" {
		t.Fatalf("unexpected CSV parse: %+v", txs)
	}

	ofxRaw := []byte(`<OFX><BANKMSGSRSV1><STMTTRNRS><STMTRS><BANKTRANLIST>
<STMTTRN><TRNTYPE>DEBIT<DTPOSTED>20270108120000<TRNAMT>-64.25<NAME>Sample Gas Station<MEMO>Fuel</STMTTRN>
</BANKTRANLIST></STMTRS></STMTTRNRS></BANKMSGSRSV1></OFX>`)
	ofxTxs := ParseOFXTransactions(ofxRaw)
	if len(ofxTxs) != 1 || ofxTxs[0].Date != "2027-01-08" || ofxTxs[0].Amount != -64.25 || ofxTxs[0].Title != "Sample Gas Station" {
		t.Fatalf("unexpected OFX parse: %+v", ofxTxs)
	}
}
